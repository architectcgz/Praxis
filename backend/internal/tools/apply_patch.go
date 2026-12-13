package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const applyPatchMaxBytes = 512 * 1024

var errPatchNonUTF8 = errors.New("apply_patch supports UTF-8 text files only")

const patchInputSchema = `{
  "type": "object",
  "properties": {
    "patch": {
      "type": "string",
      "minLength": 1,
      "maxLength": %[1]d,
      "description": "Patch text in apply_patch format; maxLength is in chars, UTF-8 input must not exceed %[1]d bytes"
    },
    "path": {
      "type": "string",
      "description": "Base directory for relative patch paths (absolute or project-relative); defaults to project root"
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

// NewApplyPatch 构造仅主代理可用的本地受审批补丁写入工具。
func NewApplyPatch() Tool {
	return Function[patchArguments]{
		Name:             ToolNameApplyPatch,
		Role:             core.AgentRolePrimary,
		InitiallyExposed: true,
		Description: "Apply one or more patches to local files (preferred over shell redirects or sed for edits). " +
			"The patch must use *** Begin Patch, *** Update File, *** Add File, *** Delete File, and *** End Patch. " +
			"Optional path sets the base directory (defaults to the project root); absolute paths are also allowed. " +
			"All targets are validated before writing; no file is modified if any target is invalid.",
		InputSchema: json.RawMessage(fmt.Sprintf(patchInputSchema, applyPatchMaxBytes)),
		DefaultArguments: func() patchArguments {
			return patchArguments{Path: "."}
		},
		PrepareArguments: func(args patchArguments, env Environment) (patchArguments, *CallError) {
			if args.Patch == "" {
				return args, invalidToolCallError("patch", "required", "apply_patch requires patch.", nil)
			}
			if len(args.Patch) > applyPatchMaxBytes {
				return args, invalidToolCallError(
					"patch",
					"invalid",
					fmt.Sprintf("apply_patch patch must not exceed %d UTF-8 bytes.", applyPatchMaxBytes),
					nil,
				)
			}
			// 基准目录可选（省略时默认当前项目根目录）；规范化后再基于该目录解析补丁内各目标文件路径并判重。
			normalizedPath, pathErr := preparePath(env.ProjectPath, args.Path, true)
			if pathErr != nil {
				return args, pathErr
			}
			operations, parseErr := parsePatch(normalizedPath, args.Patch)
			if parseErr != nil {
				return args, parseErr
			}
			args.Path = normalizedPath
			args.operations = operations
			return args, nil
		},
		Execute: func(ctx context.Context, args patchArguments, _ Environment) ToolResult {
			return applyPatch(ctx, args)
		},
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

// applyPatch 原子校验并应用 Prepare 阶段已解析的补丁操作。
func applyPatch(ctx context.Context, args patchArguments) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	changes, results, err := prepareChanges(ctx, args.operations)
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
	operations []operation,
) ([]fileChange, []fileResult, error) {
	changes := make([]fileChange, 0, len(operations)+1)
	results := make([]fileResult, 0, len(operations))

	for _, op := range operations {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		switch op.kind {
		case addFile:
			target, err := resolveMissingWritePath(op.target)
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
			target, mode, err := resolveExistingWritePath(op.target)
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
			target, mode, err := resolveExistingWritePath(op.target)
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

			destination, err := resolveMissingWritePath(op.moveTarget)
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

// resolveExistingWritePath 实检修改/删除目标为存在的普通文件，并复用返回的权限位供替换写盘保留。
func resolveExistingWritePath(target string) (string, fs.FileMode, error) {
	info, pathErr := statTarget(target, pathKindFile)
	if pathErr != nil {
		return "", 0, pathErr
	}
	return target, info.Mode().Perm(), nil
}

// resolveMissingWritePath 校验新增/移动目标尚不存在且最近已存在祖先路径为目录，确保后续建目录和写盘安全。
// 流程：
// 1. os.Lstat(target) 确认目标自身不存在（即使悬空符号链接也拒绝覆写）；
// 2. 从父目录逐级向上 os.Stat，找到第一个已存在祖先并确认其为目录（不是同名普通文件）。
func resolveMissingWritePath(target string) (string, error) {
	if _, err := os.Lstat(target); err == nil {
		return "", toolExecutionFailedError("Target path already exists.", errors.New("target path already exists"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", toolExecutionFailedError(
			"Failed to inspect the target path.",
			fmt.Errorf("inspect target path: %w", err),
		)
	}

	current := filepath.Dir(target)
	for {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return "", classifyPathError("path", platform.ErrNotDirectory)
			}
			return target, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", toolExecutionFailedError(
				"Failed to inspect target parent directory.",
				fmt.Errorf("inspect parent directory: %w", err),
			)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", toolExecutionFailedError("Target parent volume or root does not exist.", err)
		}
		current = parent
	}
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
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return nil, platform.ErrNotDirectory
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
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
				if info, statErr := os.Stat(target); statErr != nil {
					return created, statErr
				} else if !info.IsDir() {
					return created, platform.ErrNotDirectory
				}
				continue
			}
			return created, err
		}
		created = append(created, target)
	}
	return created, nil
}
