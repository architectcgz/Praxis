package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"praxis/core"
	"praxis/internal/memory"
)

// MemoryStore 是长期记忆工具消费的最小读写检索接口。
type MemoryStore interface {
	ReadProfile() (string, error)
	WriteProfile(content string, appendMode bool) error
	ReadNote(name string) (string, error)
	WriteNote(name, content string, appendMode bool) error
	ListNotes() ([]memory.NoteInfo, error)
	Search(query string, limit int) ([]memory.SearchMatch, error)
}

type memoryReadArgs struct {
	Target string `json:"target"`
}

type memoryWriteArgs struct {
	Target  string `json:"target"`
	Content string `json:"content"`
	Mode    string `json:"mode,omitempty"`
}

type memorySearchArgs struct {
	Query string `json:"query"`
	Limit *int   `json:"limit,omitempty"`
}

var (
	memoryReadSchema = json.RawMessage(`{
		"type": "object",
		"properties": {
			"target": {
				"type": "string",
				"description": "What to read: 'profile' for the core user profile, 'list' to list all topic notes, or a note slug name (e.g. 'work-notes')."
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
				"description": "'profile' to update the core user profile, or a lowercase slug name (a-z, 0-9, '-', '_') for a topic note."
			},
			"content": {
				"type": "string",
				"description": "Markdown content to write or append."
			},
			"mode": {
				"type": "string",
				"enum": ["overwrite", "append"],
				"description": "Write mode: 'append' (default for notes) or 'overwrite' (replace entire file)."
			}
		},
		"required": ["target", "content"],
		"additionalProperties": false
	}`)

	memorySearchSchema = json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {
				"type": "string",
				"description": "Keywords to search across the user profile and all saved memory notes."
			},
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 30,
				"description": "Maximum number of matching snippets to return (default 10)."
			}
		},
		"required": ["query"],
		"additionalProperties": false
	}`)
)

// NewMemoryTools 构造长期记忆读写与检索工具集（默认直出、免审批，读/搜可委派子代理）。
func NewMemoryTools(store MemoryStore) []Tool {
	return []Tool{
		newMemoryReadTool(store),
		newMemoryWriteTool(store),
		newMemorySearchTool(store),
	}
}

func newMemoryReadTool(store MemoryStore) Tool {
	return Function[memoryReadArgs]{
		Name: ToolNameMemoryRead,
		Description: "Read the user's persistent profile, list all saved memory notes, " +
			"or read a specific memory note by slug name.",
		InputSchema:       memoryReadSchema,
		InputSchemaObject: decodeStaticSchemaObject(memoryReadSchema),
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   true,
		PrepareArguments: func(args memoryReadArgs, _ Environment) (memoryReadArgs, *CallError) {
			target := strings.ToLower(strings.TrimSpace(args.Target))
			if target == "" {
				return args, invalidToolCallError("target", "required", "Target is required ('profile', 'list', or a note slug).", nil)
			}
			if target != "profile" && target != "list" && !memory.ValidNoteName(target) {
				return args, invalidToolCallError("target", "invalid", "Target must be 'profile', 'list', or a lowercase note slug (a-z, 0-9, '-', '_').", nil)
			}
			args.Target = target
			return args, nil
		},
		Execute: func(_ context.Context, args memoryReadArgs, _ Environment) ToolResult {
			switch args.Target {
			case "profile":
				content, err := store.ReadProfile()
				if err != nil {
					return toolExecutionFailedResult("Failed to read memory profile.", err)
				}
				return jsonResult(struct {
					Target  string `json:"target"`
					Content string `json:"content"`
				}{
					Target:  "profile",
					Content: content,
				})
			case "list":
				notes, err := store.ListNotes()
				if err != nil {
					return toolExecutionFailedResult("Failed to list memory notes.", err)
				}
				return jsonResult(struct {
					Notes []memory.NoteInfo `json:"notes"`
				}{
					Notes: notes,
				})
			default:
				content, err := store.ReadNote(args.Target)
				if err != nil {
					if errors.Is(err, core.ErrNotFound) {
						return toolExecutionFailedResult("Memory note does not exist.", err)
					}
					return toolExecutionFailedResult("Failed to read memory note.", err)
				}
				return jsonResult(struct {
					Target  string `json:"target"`
					Content string `json:"content"`
				}{
					Target:  args.Target,
					Content: content,
				})
			}
		},
	}
}

func newMemoryWriteTool(store MemoryStore) Tool {
	return Function[memoryWriteArgs]{
		Name: ToolNameMemoryWrite,
		Description: "Persist durable user preferences, facts, or topic notes to local long-term memory. " +
			"Use target='profile' for core facts injected into every conversation, " +
			"or a lowercase slug name for topic/daily notes.",
		InputSchema:       memoryWriteSchema,
		InputSchemaObject: decodeStaticSchemaObject(memoryWriteSchema),
		Role:              core.AgentRolePrimary,
		IsReadOnly:        false,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   false,
		PrepareArguments: func(args memoryWriteArgs, _ Environment) (memoryWriteArgs, *CallError) {
			target := strings.ToLower(strings.TrimSpace(args.Target))
			if target == "" {
				return args, invalidToolCallError("target", "required", "Target is required.", nil)
			}
			if target != "profile" && !memory.ValidNoteName(target) {
				return args, invalidToolCallError("target", "invalid", "Target must be 'profile' or a lowercase slug (a-z, 0-9, '-', '_').", nil)
			}
			if strings.TrimSpace(args.Content) == "" {
				return args, invalidToolCallError("content", "required", "Content cannot be empty.", nil)
			}
			mode := strings.ToLower(strings.TrimSpace(args.Mode))
			if mode == "" {
				mode = "append"
			}
			if mode != "overwrite" && mode != "append" {
				return args, invalidToolCallError("mode", "invalid", "Mode must be 'overwrite' or 'append'.", nil)
			}
			args.Target = target
			args.Mode = mode
			return args, nil
		},
		Execute: func(_ context.Context, args memoryWriteArgs, _ Environment) ToolResult {
			appendMode := args.Mode == "append"
			var err error
			if args.Target == "profile" {
				err = store.WriteProfile(args.Content, appendMode)
			} else {
				err = store.WriteNote(args.Target, args.Content, appendMode)
			}
			if err != nil {
				return toolExecutionFailedResult("Failed to save memory.", err)
			}
			return jsonResult(struct {
				Saved  bool   `json:"saved"`
				Target string `json:"target"`
				Mode   string `json:"mode"`
			}{
				Saved:  true,
				Target: args.Target,
				Mode:   args.Mode,
			})
		},
	}
}

func newMemorySearchTool(store MemoryStore) Tool {
	return Function[memorySearchArgs]{
		Name: ToolNameMemorySearch,
		Description: "Search across the user's persistent profile and all saved memory notes by keywords, " +
			"returning matching snippets.",
		InputSchema:       memorySearchSchema,
		InputSchemaObject: decodeStaticSchemaObject(memorySearchSchema),
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   true,
		PrepareArguments: func(args memorySearchArgs, _ Environment) (memorySearchArgs, *CallError) {
			q := strings.TrimSpace(args.Query)
			if q == "" {
				return args, invalidToolCallError("query", "required", "Search query is required.", nil)
			}
			args.Query = q
			if args.Limit != nil && (*args.Limit < 1 || *args.Limit > 30) {
				return args, invalidToolCallError("limit", "out_of_range", "Limit must be between 1 and 30.", nil)
			}
			return args, nil
		},
		Execute: func(_ context.Context, args memorySearchArgs, _ Environment) ToolResult {
			limit := 10
			if args.Limit != nil {
				limit = *args.Limit
			}
			matches, err := store.Search(args.Query, limit)
			if err != nil {
				return toolExecutionFailedResult("Failed to search memory.", err)
			}
			return jsonResult(struct {
				Matches []memory.SearchMatch `json:"matches"`
			}{
				Matches: matches,
			})
		},
	}
}
