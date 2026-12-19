package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	listDirDefaultMaxEntries = 200
	listDirMaxEntriesLimit   = 1000
)

var listDirSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "Directory path to list (absolute or relative to the working directory); defaults to '.'."
    },
    "maxEntries": {
      "type": "integer",
      "minimum": 1,
      "maximum": 1000,
      "description": "Maximum number of entries to return (default 200, max 1000)."
    },
    "includeHidden": {
      "type": "boolean",
      "description": "Include dotfiles/directories starting with '.' (default false; .env files are always hidden)."
    }
  },
  "additionalProperties": false
}`)

type listDirArgs struct {
	Path          string `json:"path"`
	MaxEntries    *int   `json:"maxEntries,omitempty"`
	IncludeHidden bool   `json:"includeHidden,omitempty"`
}

type dirEntryItem struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
}

// NewListDir 构造基于 PathGuard.ResolveRead 的只读目录列表工具。
func NewListDir(guard toolcore.PathGuard) toolcore.Tool {
	return toolcore.Function[listDirArgs]{
		Name:         ToolNameListDir,
		Description:  "List files and subdirectories in a local directory (read-only, approval-free).",
		InputSchema:  listDirSchema,
		ReadOnly:     true,
		SkipApproval: true,
		DefaultArgs: func() listDirArgs {
			return listDirArgs{
				Path:       ".",
				MaxEntries: new(listDirDefaultMaxEntries),
			}
		},
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args listDirArgs) (listDirArgs, error) {
			if strings.TrimSpace(args.Path) == "" {
				args.Path = "."
			}
			if args.MaxEntries == nil {
				args.MaxEntries = new(listDirDefaultMaxEntries)
			}
			if *args.MaxEntries < 1 || *args.MaxEntries > listDirMaxEntriesLimit {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("maxEntries 必须在 1 到 %d 之间。", listDirMaxEntriesLimit),
					fmt.Errorf("list_dir maxEntries %d out of range", *args.MaxEntries),
				)
			}
			resolved, err := guard.ResolveRead(env, args.Path)
			if err != nil {
				return args, err
			}
			args.Path = resolved
			return args, nil
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args listDirArgs) (toolcore.ToolResult, error) {
			return executeListDir(ctx, args)
		},
	}
}

func executeListDir(ctx context.Context, args listDirArgs) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrNotFound,
			"目标目录不存在或无法访问。",
			fmt.Errorf("stat dir %q: %w", args.Path, err),
		)
	}
	if !info.IsDir() {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"list_dir 的目标路径必须是目录。",
			fmt.Errorf("path %q is not a directory", args.Path),
		)
	}

	rawEntries, err := os.ReadDir(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"读取目录内容失败。",
			fmt.Errorf("read dir %q: %w", args.Path, err),
		)
	}

	items := make([]dirEntryItem, 0, min(len(rawEntries), *args.MaxEntries))
	for _, entry := range rawEntries {
		name := entry.Name()
		if strings.HasPrefix(strings.ToLower(name), ".env") {
			continue
		}
		if !args.IncludeHidden && strings.HasPrefix(name, ".") {
			continue
		}
		kind := "file"
		var sizeBytes int64
		switch {
		case platform.IsLinkMode(entry.Type()):
			kind = "symlink"
		case entry.IsDir():
			kind = "dir"
		default:
			if entryInfo, infoErr := entry.Info(); infoErr == nil && entryInfo.Mode().IsRegular() {
				sizeBytes = entryInfo.Size()
			}
		}
		items = append(items, dirEntryItem{
			Name:      name,
			Kind:      kind,
			SizeBytes: sizeBytes,
		})
	}

	slices.SortFunc(items, func(a, b dirEntryItem) int {
		if a.Kind != b.Kind {
			if a.Kind == "dir" {
				return -1
			}
			if b.Kind == "dir" {
				return 1
			}
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	truncated := false
	if len(items) > *args.MaxEntries {
		items = items[:*args.MaxEntries]
		truncated = true
	}

	return jsonResult(struct {
		Path      string         `json:"path"`
		Entries   []dirEntryItem `json:"entries"`
		Truncated bool           `json:"truncated,omitempty"`
	}{
		Path:      args.Path,
		Entries:   items,
		Truncated: truncated,
	})
}
