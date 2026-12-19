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
	"praxis/internal/toolcore"
)

const writeFileMaxBytes = 2 << 20

var writeFileSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "Target file path to create or atomically overwrite (relative to working directory or absolute)."
    },
    "content": {
      "type": "string",
      "description": "Full UTF-8 text content to write (max 2 MiB)."
    },
    "createDirs": {
      "type": "boolean",
      "description": "Create missing parent directories automatically (default true)."
    }
  },
  "required": ["path", "content"],
  "additionalProperties": false
}`)

type writeFileArgs struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	CreateDirs *bool  `json:"createDirs,omitempty"`
}

// NewWriteFile 构造原子写文件工具（临时文件 + Sync + Rename），受 PathGuard.ResolveWrite 与审批门控保护。
func NewWriteFile(guard toolcore.PathGuard) toolcore.Tool {
	return toolcore.Function[writeFileArgs]{
		Name:         ToolNameWriteFile,
		Description:  "Create or atomically overwrite a local UTF-8 text file. Requires approval.",
		InputSchema:  writeFileSchema,
		ReadOnly:     false,
		SkipApproval: false,
		DefaultArgs: func() writeFileArgs {
			return writeFileArgs{CreateDirs: new(true)}
		},
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args writeFileArgs) (writeFileArgs, error) {
			if !utf8.ValidString(args.Content) {
				return args, core.NewError(
					core.ErrInvalidInput,
					"写入内容必须是有效的 UTF-8 文本。",
					errors.New("write_file content must be valid UTF-8"),
				)
			}
			if len(args.Content) > writeFileMaxBytes {
				return args, core.NewError(
					core.ErrInvalidInput,
					"写入内容超出 2 MiB 上限。",
					fmt.Errorf("write_file content exceeds %d bytes", writeFileMaxBytes),
				)
			}
			resolved, err := guard.ResolveWrite(env, args.Path)
			if err != nil {
				return args, err
			}
			args.Path = resolved
			if args.CreateDirs == nil {
				args.CreateDirs = new(true)
			}
			return args, nil
		},
		DescribeCall: func(args writeFileArgs, _ toolcore.Environment) (string, string) {
			summary := fmt.Sprintf("write_file %s (%d bytes)", args.Path, len(args.Content))
			preview := truncateUTF8(args.Content, 320)
			return summary, preview
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args writeFileArgs) (toolcore.ToolResult, error) {
			return executeWriteFile(ctx, args)
		},
	}
}

func executeWriteFile(ctx context.Context, args writeFileArgs) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}

	perm := fs.FileMode(0o644)
	created := true
	if info, err := os.Lstat(args.Path); err == nil {
		if platform.IsLinkMode(info.Mode()) {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrInvalidInput,
				"禁止通过 write_file 覆盖符号链接。",
				fmt.Errorf("refusing to overwrite symlink %q", args.Path),
			)
		}
		if info.IsDir() {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrInvalidInput,
				"目标路径是一个目录，无法写入文件。",
				fmt.Errorf("target %q is a directory", args.Path),
			)
		}
		perm = info.Mode().Perm()
		created = false
	} else if !errors.Is(err, os.ErrNotExist) {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"检查写入目标路径失败。",
			fmt.Errorf("lstat %q: %w", args.Path, err),
		)
	}

	parentDir := filepath.Dir(args.Path)
	if *args.CreateDirs {
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrInternal,
				"创建目标文件的父目录失败。",
				fmt.Errorf("mkdir %q: %w", parentDir, err),
			)
		}
	}

	if err := atomicWriteTextFile(args.Path, args.Content, perm); err != nil {
		return toolcore.ToolResult{}, err
	}
	return jsonResult(struct {
		Path         string `json:"path"`
		BytesWritten int    `json:"bytesWritten"`
		Created      bool   `json:"created"`
	}{
		Path:         args.Path,
		BytesWritten: len(args.Content),
		Created:      created,
	})
}

func atomicWriteTextFile(targetPath, content string, perm fs.FileMode) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".praxis-write-*.tmp")
	if err != nil {
		return core.NewError(
			core.ErrInternal,
			"创建写入临时文件失败。",
			fmt.Errorf("create temp file in %q: %w", dir, err),
		)
	}
	tmpPath := tmp.Name()
	cleanup := func(primary error, needClose bool) error {
		if needClose {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
		return core.NewError(core.ErrInternal, "原子写入文件失败。", primary)
	}

	if _, err := tmp.WriteString(content); err != nil {
		return cleanup(fmt.Errorf("write temp file: %w", err), true)
	}
	if err := tmp.Chmod(perm); err != nil {
		// Windows 部分文件系统权限调整非致命，仅在常规 chmod 失败时继续同步。
		_ = err
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(fmt.Errorf("sync temp file: %w", err), true)
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close temp file: %w", err), false)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return cleanup(fmt.Errorf("rename temp file to %q: %w", targetPath, err), false)
	}
	_ = platform.SyncDir(dir)
	return nil
}
