package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const editFileMaxBytes = 4 << 20

var editFileSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "Existing UTF-8 file path to edit (relative to working directory or absolute)."
    },
    "oldText": {
      "type": "string",
      "minLength": 1,
      "description": "Exact unique text snippet to replace."
    },
    "newText": {
      "type": "string",
      "description": "Replacement text (may be empty to delete oldText)."
    }
  },
  "required": ["path", "oldText", "newText"],
  "additionalProperties": false
}`)

type editFileArgs struct {
	Path    string `json:"path"`
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
}

// NewEditFile 构造精确唯一替换的文件编辑工具，受 PathGuard.ResolveWrite 与审批门控保护。
func NewEditFile(guard toolcore.PathGuard) toolcore.Tool {
	return toolcore.Function[editFileArgs]{
		Name: ToolNameEditFile,
		Description: "Edit an existing UTF-8 text file by replacing one unique exact occurrence of oldText " +
			"with newText. Atomic write; requires approval.",
		InputSchema:  editFileSchema,
		ReadOnly:     false,
		SkipApproval: false,
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args editFileArgs) (editFileArgs, error) {
			if args.OldText == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"oldText 不能为空。",
					errors.New("edit_file requires non-empty oldText"),
				)
			}
			if args.OldText == args.NewText {
				return args, core.NewError(
					core.ErrInvalidInput,
					"oldText 与 newText 完全相同，无需修改。",
					errors.New("edit_file oldText and newText are identical"),
				)
			}
			if !utf8.ValidString(args.OldText) || !utf8.ValidString(args.NewText) {
				return args, core.NewError(
					core.ErrInvalidInput,
					"替换文本必须是有效的 UTF-8 字符串。",
					errors.New("edit_file text must be valid UTF-8"),
				)
			}
			resolved, err := guard.ResolveWrite(env, args.Path)
			if err != nil {
				return args, err
			}
			args.Path = resolved
			return args, nil
		},
		DescribeCall: func(args editFileArgs, _ toolcore.Environment) (string, string) {
			summary := fmt.Sprintf("edit_file %s", args.Path)
			preview := fmt.Sprintf(
				"--- old\n%s\n+++ new\n%s",
				truncateUTF8(args.OldText, 180),
				truncateUTF8(args.NewText, 180),
			)
			return summary, preview
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args editFileArgs) (toolcore.ToolResult, error) {
			return executeEditFile(ctx, args)
		},
	}
}

func executeEditFile(ctx context.Context, args editFileArgs) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	info, err := platform.LstatFile(args.Path)
	if err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrNotFound,
				"待编辑的目标文件不存在。",
				fmt.Errorf("edit_file %q: %w", args.Path, err),
			)
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"edit_file 仅支持修改普通非符号链接文件。",
			fmt.Errorf("edit_file %q: %w", args.Path, err),
		)
	}
	if info.Size() > editFileMaxBytes {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"目标文件超过 4 MiB，无法通过 edit_file 编辑。",
			fmt.Errorf("file %q exceeds %d bytes", args.Path, editFileMaxBytes),
		)
	}

	raw, err := os.ReadFile(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"读取待编辑文件失败。",
			fmt.Errorf("read %q: %w", args.Path, err),
		)
	}
	if !utf8.Valid(raw) {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"目标文件不是有效的 UTF-8 文本文件。",
			fmt.Errorf("file %q is not valid UTF-8", args.Path),
		)
	}

	updated, err := replaceExactUnique(string(raw), args.OldText, args.NewText)
	if err != nil {
		return toolcore.ToolResult{}, err
	}
	if err := atomicWriteTextFile(args.Path, updated, info.Mode().Perm()); err != nil {
		return toolcore.ToolResult{}, err
	}
	return jsonResult(struct {
		Path         string `json:"path"`
		Replacements int    `json:"replacements"`
		BytesWritten int    `json:"bytesWritten"`
	}{
		Path:         args.Path,
		Replacements: 1,
		BytesWritten: len(updated),
	})
}

func replaceExactUnique(content, oldText, newText string) (string, error) {
	if count := strings.Count(content, oldText); count > 0 {
		if count > 1 {
			return "", core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("oldText 在文件中命中了 %d 处，请补充更多上下文使其唯一。", count),
				fmt.Errorf("oldText matched %d occurrences; expected unique match", count),
			)
		}
		return strings.Replace(content, oldText, newText, 1), nil
	}

	// 兼容 Windows CRLF 文件与模型输出 LF 换行符的精确匹配，替换后保留原文件换行风格。
	hasCRLF := strings.Contains(content, "\r\n")
	if hasCRLF {
		normContent := strings.ReplaceAll(content, "\r\n", "\n")
		normOld := strings.ReplaceAll(oldText, "\r\n", "\n")
		normNew := strings.ReplaceAll(newText, "\r\n", "\n")
		count := strings.Count(normContent, normOld)
		if count == 1 {
			replaced := strings.Replace(normContent, normOld, normNew, 1)
			return strings.ReplaceAll(replaced, "\n", "\r\n"), nil
		}
		if count > 1 {
			return "", core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("oldText 在文件中命中了 %d 处，请补充更多上下文使其唯一。", count),
				fmt.Errorf("oldText matched %d occurrences after CRLF normalization", count),
			)
		}
	}

	return "", core.NewError(
		core.ErrNotFound,
		"未在目标文件中找到与 oldText 完全匹配的片段。",
		errors.New("oldText not found in target file"),
	)
}
