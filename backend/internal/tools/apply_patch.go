package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

var errPatchNonUTF8 = errors.New("apply_patch supports UTF-8 text files only")

const patchInputSchema = `{
  "type": "object",
  "properties": {
    "patch": {
      "type": "string",
      "minLength": 1,
      "maxLength": %[1]d,
      "description": "使用 apply_patch 格式描述的文件补丁；maxLength 按字符计，实际 UTF-8 输入不得超过 %[1]d 字节"
    },
    "path": {
      "type": "string",
      "description": "补丁目标根目录，可以是绝对路径或相对于项目根目录的路径；省略时使用项目根目录"
    }
  },
  "required": ["patch"],
  "additionalProperties": false
}`

type patchArguments struct {
	Patch      string `json:"patch"`
	Path       string `json:"path"`
	operations []operation
}

// NewApplyPatch 构造仅主代理可用的项目目录内受审批补丁写入工具。
func NewApplyPatch(maxPatchBytes int) Tool {
	return Function[patchArguments]{
		Name:             ToolNameApplyPatch,
		Role:             core.AgentRolePrimary,
		InitiallyExposed: true,
		Description: "在已授权的项目目录内应用一个或多个文件补丁。" +
			"patch 必须使用 *** Begin Patch、*** Update File、*** Add File、*** Delete File 和 *** End Patch 格式；" +
			"path 可选，省略时按项目根目录解析。所有目标文件会先完成格式、内容和写入范围校验，" +
			"任一目标无效时不会写入文件。",
		InputSchema: json.RawMessage(fmt.Sprintf(patchInputSchema, maxPatchBytes)),
		DefaultArguments: func() patchArguments {
			return patchArguments{Path: "."}
		},
		PrepareArguments: func(args patchArguments, env Environment) (patchArguments, *CallError) {
			if args.Patch == "" {
				return args, invalidToolCallError("patch", "required", "apply_patch requires patch.", nil)
			}
			if len(args.Patch) > maxPatchBytes {
				return args, invalidToolCallError(
					"patch",
					"invalid",
					fmt.Sprintf("apply_patch patch must not exceed %d UTF-8 bytes.", maxPatchBytes),
					nil,
				)
			}
			if strings.TrimSpace(args.Path) == "" {
				args.Path = "."
			}
			normalizedPath, err := normalizePathInRoot(env.ProjectPath, args.Path)
			if err != nil {
				return args, classifyPathError("path", err)
			}
			operations, parseErr := parsePatch(args.Patch)
			if parseErr != nil {
				return args, parseErr
			}
			args.Path = normalizedPath
			args.operations = operations
			return args, nil
		},
		Execute: applyPatch,
	}
}

type fileChange struct {
	path      string
	content   []byte
	mode      fs.FileMode
	delete    bool
	existed   bool
	temporary string
	backup    string
	installed bool
}

type fileResult struct {
	Path   string `json:"path"`
	From   string `json:"from,omitempty"`
	Action string `json:"action"`
}

type patchOutput struct {
	Files []fileResult `json:"files"`
}

// applyPatch 在项目目录内原子校验并应用 Prepare 阶段已解析的补丁操作。
func applyPatch(ctx context.Context, args patchArguments, env Environment) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	realPatchRoot, pathErr := resolvePatchDirectory(args.Path, env.ProjectPath)
	if pathErr != nil {
		return pathErr.Result()
	}
	realProjectRoot, err := filepath.EvalSymlinks(env.ProjectPath)
	if err != nil {
		return toolExecutionFailedResult(
			"Failed to access the project root directory.",
			fmt.Errorf("resolve project root: %w", err),
		)
	}
	realProjectRoot = filepath.Clean(realProjectRoot)

	changes, results, err := prepareChanges(ctx, realPatchRoot, realProjectRoot, args.operations)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
		}
		if callErr, ok := errors.AsType[*CallError](err); ok {
			return callErr.Result()
		}
		return toolExecutionFailedResult("Failed to prepare patch changes.", err)
	}
	encoded, err := json.Marshal(patchOutput{Files: results})
	if err != nil {
		return toolExecutionFailedResult(
			"Failed to encode apply_patch output.",
			fmt.Errorf("encode apply_patch result: %w", err),
		)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	if err := commitChanges(changes); err != nil {
		return toolExecutionFailedResult("Failed to write patched files to disk.", err)
	}
	return NewToolSuccess(string(encoded))
}

func prepareChanges(
	ctx context.Context,
	patchRoot string,
	projectRoot string,
	operations []operation,
) ([]fileChange, []fileResult, error) {
	changes := make([]fileChange, 0, len(operations)+1)
	results := make([]fileResult, 0, len(operations))

	for _, op := range operations {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		rawSource := filepath.Join(patchRoot, filepath.FromSlash(op.path))
		switch op.kind {
		case addFile:
			target, err := resolveMissingWritePath(rawSource, projectRoot)
			if err != nil {
				return nil, nil, err
			}
			content, err := op.apply(nil)
			if err != nil {
				return nil, nil, toolExecutionFailedError("Failed to construct added file content.", err)
			}
			changes = append(changes, fileChange{
				path:    target,
				content: content,
				mode:    0o644,
			})
			results = append(results, fileResult{Path: op.path, Action: "added"})

		case deleteFile:
			target, mode, err := resolveExistingWritePath(rawSource, projectRoot)
			if err != nil {
				return nil, nil, err
			}
			changes = append(changes, fileChange{
				path:    target,
				mode:    mode,
				delete:  true,
				existed: true,
			})
			results = append(results, fileResult{Path: op.path, Action: "deleted"})

		case updateFile:
			target, mode, err := resolveExistingWritePath(rawSource, projectRoot)
			if err != nil {
				return nil, nil, err
			}
			content, err := readPatchSourceFile(target)
			if err != nil {
				cause := fmt.Errorf("update target %q: %w", op.path, err)
				if errors.Is(err, errPatchNonUTF8) {
					return nil, nil, toolExecutionFailedError("apply_patch supports UTF-8 text files only.", cause)
				}
				return nil, nil, toolExecutionFailedError("Failed to read the target file for patching.", cause)
			}
			updated, err := op.apply(content)
			if err != nil {
				return nil, nil, toolExecutionFailedError(
					"Patch hunk context did not match the current file content. Re-read the file and regenerate the patch.",
					fmt.Errorf("update target %q: %w", op.path, err),
				)
			}
			if op.moveTo == "" {
				changes = append(changes, fileChange{
					path:    target,
					content: updated,
					mode:    mode,
					existed: true,
				})
				results = append(results, fileResult{Path: op.path, Action: "updated"})
				continue
			}

			rawDest := filepath.Join(patchRoot, filepath.FromSlash(op.moveTo))
			destination, err := resolveMissingWritePath(rawDest, projectRoot)
			if err != nil {
				return nil, nil, err
			}
			changes = append(changes,
				fileChange{
					path:    target,
					mode:    mode,
					delete:  true,
					existed: true,
				},
				fileChange{
					path:    destination,
					content: updated,
					mode:    mode,
				},
			)
			results = append(results, fileResult{
				Path:   op.moveTo,
				From:   op.path,
				Action: "moved",
			})

		default:
			return nil, nil, invalidToolCallError(
				"patch",
				"invalid",
				"Patch contains an unknown file operation.",
				errors.New("patch contains an unknown file operation"),
			)
		}
	}
	return changes, results, nil
}

func resolvePatchDirectory(targetPath, projectRoot string) (string, *CallError) {
	realPath, err := platform.ResolveInRoot(projectRoot, targetPath)
	if err != nil {
		return "", classifyPathError("path", err)
	}
	if _, err := platform.LstatDir(realPath); err != nil {
		return "", classifyPathError("path", err)
	}
	return realPath, nil
}

func resolveExistingWritePath(candidate, projectRoot string) (string, fs.FileMode, error) {
	realPath, err := platform.ResolveInRoot(projectRoot, candidate)
	if err != nil {
		return "", 0, classifyPathError("path", err)
	}
	info, err := platform.LstatFile(realPath)
	if err != nil {
		return "", 0, classifyPathError("path", err)
	}
	return realPath, info.Mode().Perm(), nil
}

// resolveMissingWritePath 自顶向下逐段校验真实父链无符号链接，再核验目标尚不存在，杜绝经由符号链接探测根目录外文件。
func resolveMissingWritePath(candidate, projectRoot string) (string, error) {
	normalized, err := platform.NormalizePathInRoot(projectRoot, candidate)
	if err != nil {
		return "", classifyPathError("path", err)
	}
	if platform.PathKey(normalized) == platform.PathKey(projectRoot) {
		return "", toolExecutionFailedError("Target path already exists.", errors.New("target path already exists"))
	}
	if _, err := platform.LstatDir(projectRoot); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return "", toolExecutionFailedError(
				"Project root directory does not exist.",
				errors.New("project root directory does not exist"),
			)
		}
		return "", classifyPathError("path", err)
	}

	parentDir := filepath.Dir(normalized)
	relParent, err := filepath.Rel(projectRoot, parentDir)
	if err != nil {
		return "", invalidToolCallError(
			"path",
			"path_outside_root",
			"Path must stay within the allowed directory.",
			platform.ErrPathOutsideRoot,
		)
	}
	if relParent != "." {
		current := projectRoot
		for segment := range strings.SplitSeq(filepath.ToSlash(relParent), "/") {
			current = filepath.Join(current, segment)
			if _, dirErr := platform.LstatDir(current); dirErr != nil {
				if errors.Is(dirErr, platform.ErrPathNotFound) {
					return normalized, nil
				}
				return "", classifyPathError("path", dirErr)
			}
		}
	}

	info, err := os.Lstat(normalized)
	if err == nil {
		if platform.IsLinkMode(info.Mode()) {
			return "", classifyPathError("path", platform.ErrSymlinkNotAllowed)
		}
		return "", toolExecutionFailedError("Target path already exists.", errors.New("target path already exists"))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", toolExecutionFailedError("Failed to inspect the target path.", fmt.Errorf("inspect target path: %w", err))
	}
	return normalized, nil
}

func readPatchSourceFile(path string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read source file: %w", err)
	}
	if !utf8.Valid(content) {
		return nil, errPatchNonUTF8
	}
	return content, nil
}

func commitChanges(changes []fileChange) (retErr error) {
	var createdDirs []string
	committed := false

	removeTemporaries := func() {
		for index := range changes {
			change := &changes[index]
			if change.temporary != "" {
				_ = os.Remove(change.temporary)
				change.temporary = ""
			}
		}
	}
	removeBackups := func() {
		for index := range changes {
			change := &changes[index]
			if change.backup != "" {
				_ = os.Remove(change.backup)
				change.backup = ""
			}
		}
	}
	removeCreatedDirs := func() {
		for index := len(createdDirs) - 1; index >= 0; index-- {
			_ = os.Remove(createdDirs[index])
		}
	}
	rollback := func() error {
		var rollbackErrs []error
		for index := len(changes) - 1; index >= 0; index-- {
			change := &changes[index]
			if change.installed {
				if err := os.Remove(change.path); err != nil && !errors.Is(err, os.ErrNotExist) {
					rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback remove %q: %w", change.path, err))
				}
				change.installed = false
			}
			if change.backup != "" {
				if err := os.Rename(change.backup, change.path); err != nil {
					rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback restore %q: %w", change.path, err))
				} else {
					change.backup = ""
				}
			}
		}
		removeTemporaries()
		removeCreatedDirs()
		return errors.Join(rollbackErrs...)
	}

	defer func() {
		if committed {
			return
		}
		if rollbackErr := rollback(); rollbackErr != nil {
			retErr = errors.Join(retErr, rollbackErr)
		}
	}()

	for index := range changes {
		change := &changes[index]
		if change.delete {
			continue
		}
		made, err := ensureParentDirs(filepath.Dir(change.path))
		createdDirs = append(createdDirs, made...)
		if err != nil {
			return fmt.Errorf("create target directory: %w", err)
		}

		temporary, err := os.CreateTemp(filepath.Dir(change.path), ".praxis-apply-patch-")
		if err != nil {
			return fmt.Errorf("create temporary file: %w", err)
		}
		change.temporary = temporary.Name()
		if err := stageTemporaryFile(temporary, change.content, change.mode); err != nil {
			return fmt.Errorf("stage file: %w", err)
		}
	}

	for index := range changes {
		change := &changes[index]
		if !change.existed {
			continue
		}
		backup, err := os.CreateTemp(filepath.Dir(change.path), ".praxis-apply-patch-backup-")
		if err != nil {
			return fmt.Errorf("create backup file: %w", err)
		}
		backupPath := backup.Name()
		if err := backup.Close(); err != nil {
			_ = os.Remove(backupPath)
			return fmt.Errorf("prepare backup file: %w", err)
		}
		if err := os.Rename(change.path, backupPath); err != nil {
			_ = os.Remove(backupPath)
			return fmt.Errorf("preserve original file: %w", err)
		}
		change.backup = backupPath
	}

	syncedDirs := make(map[string]struct{}, len(changes))
	for index := range changes {
		change := &changes[index]
		syncedDirs[filepath.Dir(change.path)] = struct{}{}
		if change.delete {
			continue
		}
		if err := os.Rename(change.temporary, change.path); err != nil {
			return fmt.Errorf("install updated file: %w", err)
		}
		change.temporary = ""
		change.installed = true
	}
	for dir := range syncedDirs {
		if err := platform.SyncDir(dir); err != nil {
			return fmt.Errorf("sync target directory: %w", err)
		}
	}

	committed = true
	removeBackups()
	return nil
}

func stageTemporaryFile(temporary *os.File, content []byte, mode fs.FileMode) error {
	if err := temporary.Chmod(mode); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if _, err := temporary.Write(content); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(err, temporary.Close())
	}
	return temporary.Close()
}

// ensureParentDirs 逐级创建缺失的父目录并仅返回本次新建的目录，供失败回滚清理。
func ensureParentDirs(dir string) ([]string, error) {
	var missing []string
	current := filepath.Clean(dir)
	for {
		if _, err := platform.LstatDir(current); err == nil {
			break
		} else if !errors.Is(err, platform.ErrPathNotFound) {
			return nil, err
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	created := make([]string, 0, len(missing))
	for index := len(missing) - 1; index >= 0; index-- {
		target := missing[index]
		if err := os.Mkdir(target, 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				if _, dirErr := platform.LstatDir(target); dirErr != nil {
					return created, dirErr
				}
				continue
			}
			return created, err
		}
		created = append(created, target)
	}
	return created, nil
}
