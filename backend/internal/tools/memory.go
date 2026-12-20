package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"praxis/core"
	"praxis/internal/memory"
	"praxis/internal/toolcore"
)

type memoryReadArgs struct {
	Target string `json:"target"`
}

type memoryWriteArgs struct {
	Target  string `json:"target"`
	Mode    string `json:"mode,omitempty"`
	Content string `json:"content,omitempty"`
	OldText string `json:"oldText,omitempty"`
	NewText string `json:"newText,omitempty"`
}

type memorySearchArgs struct {
	Keywords string `json:"query"`
	Limit    *int   `json:"limit,omitempty"`
}

type memoryDeleteArgs struct {
	Target string `json:"target"`
}

var (
	memoryReadSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "target": {
      "type": "string",
      "description": "What to read: 'list', 'profile', 'room', 'agent', 'note:<slug>', 'room:<id>', or 'agent:<id>'."
    }
  },
  "required": ["target"],
  "additionalProperties": false
}`)

	memoryWriteSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "target": {
      "type": "string",
      "description": "Memory file to update (e.g. 'profile', 'room', 'agent', or 'note:<slug>')."
    },
    "mode": {
      "type": "string",
      "enum": ["patch", "append", "overwrite"],
      "description": "Update mode: 'patch' (exact unique oldText->newText), 'append' (default), or 'overwrite'."
    },
    "content": {
      "type": "string",
      "description": "Markdown content for 'append' or 'overwrite' modes."
    },
    "oldText": {
      "type": "string",
      "description": "Exact unique text snippet to replace when mode='patch'."
    },
    "newText": {
      "type": "string",
      "description": "Replacement text when mode='patch' (may be empty to remove oldText)."
    }
  },
  "required": ["target"],
  "additionalProperties": false
}`)

	memorySearchSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "Keywords (Chinese or English) to search across memory files visible in this scope."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 30,
      "description": "Maximum number of ranked snippets to return (default 10, max 30)."
    }
  },
  "required": ["query"],
  "additionalProperties": false
}`)

	memoryDeleteSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "target": {
      "type": "string",
      "description": "Memory file to delete within the current scope (e.g. 'note:<slug>', 'room', or 'agent')."
    }
  },
  "required": ["target"],
  "additionalProperties": false
}`)
)

// NewMemoryTools 构造基于作用域隔离视图的长期记忆读写、检索与删除工具集。
func NewMemoryTools(resolve MemoryScopeResolver) []toolcore.Tool {
	return []toolcore.Tool{
		newMemoryReadTool(resolve),
		newMemoryWriteTool(resolve),
		newMemorySearchTool(resolve),
		newMemoryDeleteTool(resolve),
	}
}

func resolveScopedMemory(
	resolve MemoryScopeResolver,
	kind core.RoomKind,
	roomID string,
	agentID string,
) (*memory.ScopedView, error) {
	if resolve == nil {
		return nil, core.NewError(
			core.ErrInternal,
			"记忆存储未初始化。",
			errors.New("memory scope resolver is nil"),
		)
	}
	view := resolve(kind, roomID, agentID)
	if view == nil {
		return nil, core.NewError(
			core.ErrInternal,
			"无法解析当前会话的记忆作用域。",
			errors.New("resolved memory scoped view is nil"),
		)
	}
	return view, nil
}

func newMemoryReadTool(resolve MemoryScopeResolver) toolcore.Tool {
	return toolcore.Function[memoryReadArgs]{
		Name:         ToolNameMemoryRead,
		Description:  "List or read Markdown memory files accessible in the current chat/room/job scope.",
		InputSchema:  memoryReadSchema,
		ReadOnly:     true,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args memoryReadArgs) (memoryReadArgs, error) {
			args.Target = strings.TrimSpace(args.Target)
			if args.Target == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请指定要读取的记忆目标（如 list、profile、room、agent 或 note:<slug>）。",
					errors.New("memory_read target is required"),
				)
			}
			return args, nil
		},
		Execute: func(_ context.Context, env toolcore.Environment, args memoryReadArgs) (toolcore.ToolResult, error) {
			view, err := resolveScopedMemory(resolve, env.RoomKind, env.RoomID, env.AgentID)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			if strings.EqualFold(args.Target, "list") {
				entries, listErr := view.List()
				if listErr != nil {
					return toolcore.ToolResult{}, listErr
				}
				return jsonResult(struct {
					Entries []memory.EntryInfo `json:"entries"`
				}{
					Entries: entries,
				})
			}
			content, readErr := view.Read(args.Target)
			if readErr != nil {
				return toolcore.ToolResult{}, readErr
			}
			return jsonResult(struct {
				Target  string `json:"target"`
				Content string `json:"content"`
			}{
				Target:  args.Target,
				Content: content,
			})
		},
	}
}

func newMemoryWriteTool(resolve MemoryScopeResolver) toolcore.Tool {
	return toolcore.Function[memoryWriteArgs]{
		Name: ToolNameMemoryWrite,
		Description: "Persist or update Markdown memory within the active scope using " +
			"mode='patch' (unique exact replace), 'append', or 'overwrite'.",
		InputSchema:  memoryWriteSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args memoryWriteArgs) (memoryWriteArgs, error) {
			args.Target = strings.TrimSpace(args.Target)
			if args.Target == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请指定要写入的记忆目标。",
					errors.New("memory_write target is required"),
				)
			}
			mode := memory.WriteMode(strings.ToLower(strings.TrimSpace(args.Mode)))
			if mode == "" {
				mode = memory.WriteModeAppend
			}
			switch mode {
			case memory.WriteModePatch:
				if args.OldText == "" {
					return args, core.NewError(
						core.ErrInvalidInput,
						"patch 模式必须提供非空的 oldText。",
						errors.New("memory_write patch requires oldText"),
					)
				}
			case memory.WriteModeAppend, memory.WriteModeOverwrite:
				if strings.TrimSpace(args.Content) == "" {
					return args, core.NewError(
						core.ErrInvalidInput,
						"append 或 overwrite 模式必须提供非空的 content。",
						errors.New("memory_write content is required"),
					)
				}
			default:
				return args, core.NewError(
					core.ErrInvalidInput,
					"mode 仅支持 patch、append 或 overwrite。",
					errors.New("invalid memory_write mode"),
				)
			}
			args.Mode = string(mode)
			return args, nil
		},
		Execute: func(_ context.Context, env toolcore.Environment, args memoryWriteArgs) (toolcore.ToolResult, error) {
			view, err := resolveScopedMemory(resolve, env.RoomKind, env.RoomID, env.AgentID)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			res, writeErr := view.Write(memory.WriteRequest{
				Target:  args.Target,
				Mode:    memory.WriteMode(args.Mode),
				Content: args.Content,
				OldText: args.OldText,
				NewText: args.NewText,
			})
			if writeErr != nil {
				return toolcore.ToolResult{}, writeErr
			}
			return jsonResult(res)
		},
	}
}

func newMemorySearchTool(resolve MemoryScopeResolver) toolcore.Tool {
	return toolcore.Function[memorySearchArgs]{
		Name:         ToolNameMemorySearch,
		Description:  "Search across scoped Markdown memory files by Chinese or English keywords, ranked by relevance.",
		InputSchema:  memorySearchSchema,
		ReadOnly:     true,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args memorySearchArgs) (memorySearchArgs, error) {
			args.Keywords = strings.TrimSpace(args.Keywords)
			if args.Keywords == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"检索关键词不能为空。",
					errors.New("memory_search keywords are required"),
				)
			}
			if args.Limit != nil && (*args.Limit < 1 || *args.Limit > 30) {
				return args, core.NewError(
					core.ErrInvalidInput,
					"limit 必须在 1 到 30 之间。",
					errors.New("memory_search limit out of range"),
				)
			}
			return args, nil
		},
		Execute: func(_ context.Context, env toolcore.Environment, args memorySearchArgs) (toolcore.ToolResult, error) {
			view, err := resolveScopedMemory(resolve, env.RoomKind, env.RoomID, env.AgentID)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			limit := 10
			if args.Limit != nil {
				limit = *args.Limit
			}
			matches, searchErr := view.Search(args.Keywords, limit)
			if searchErr != nil {
				return toolcore.ToolResult{}, searchErr
			}
			if matches == nil {
				matches = []memory.SearchMatch{}
			}
			return jsonResult(struct {
				Matches []memory.SearchMatch `json:"matches"`
			}{
				Matches: matches,
			})
		},
	}
}

func newMemoryDeleteTool(resolve MemoryScopeResolver) toolcore.Tool {
	return toolcore.Function[memoryDeleteArgs]{
		Name:         ToolNameMemoryDelete,
		Description:  "Delete a writable Markdown memory file in the active scope (profile.md cannot be deleted).",
		InputSchema:  memoryDeleteSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args memoryDeleteArgs) (memoryDeleteArgs, error) {
			args.Target = strings.TrimSpace(args.Target)
			if args.Target == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请指定要删除的记忆目标。",
					errors.New("memory_delete target is required"),
				)
			}
			return args, nil
		},
		Execute: func(_ context.Context, env toolcore.Environment, args memoryDeleteArgs) (toolcore.ToolResult, error) {
			view, err := resolveScopedMemory(resolve, env.RoomKind, env.RoomID, env.AgentID)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			if delErr := view.Delete(args.Target); delErr != nil {
				return toolcore.ToolResult{}, delErr
			}
			return jsonResult(struct {
				Deleted bool   `json:"deleted"`
				Target  string `json:"target"`
			}{
				Deleted: true,
				Target:  args.Target,
			})
		},
	}
}
