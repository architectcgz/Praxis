package tools

import (
	"context"
	"strings"
)

// ListedTool 描述 list_tools 与 load_tools 返回的单条工具目录项。
type ListedTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Delegatable bool   `json:"delegatable"`
	Loaded      bool   `json:"loaded"`
}

// ListToolsDefinition 返回系统内置元工具 list_tools 的只读定义。
func ListToolsDefinition() ToolDefinition {
	return ToolDefinition{
		Name: ToolNameListTools,
		Description: "List tools authorized for this run, including name, description, delegatable, and loaded. " +
			"Tools with loaded=false must be loaded via load_tools before calling in subsequent turns; " +
			"delegatable=true indicates read-only, approval-free tools that may be granted to subagents.",
		InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

// LoadToolsDefinition 返回系统内置元工具 load_tools 的只读定义。
func LoadToolsDefinition() ToolDefinition {
	return ToolDefinition{
		Name: ToolNameLoadTools,
		Description: "Atomically load deferred tools authorized for this run by name. " +
			"Pass a non-empty array of tool names to make them callable from the next turn; " +
			"the whole batch is rejected if any tool name is unavailable.",
		InputSchema: []byte(
			`{"type":"object","properties":{"names":{"type":"array","minItems":1,` +
				`"items":{"type":"string"},"description":"List of deferred tool names to load"}},` +
				`"required":["names"],"additionalProperties":false}`,
		),
	}
}

// NewListTools 构造绑定当前工具目录快照的 list_tools 系统元工具。
func NewListTools(list func() []ListedTool) Tool {
	definition := ListToolsDefinition()
	return Function[struct{}]{
		Name:             definition.Name,
		Description:      definition.Description,
		InputSchema:      definition.InputSchema,
		IsReadOnly:       true,
		SkipApproval:     true,
		InitiallyExposed: true,
		Execute: func(_ context.Context, _ struct{}, _ Environment) ToolResult {
			items := list()
			if items == nil {
				items = []ListedTool{}
			}
			return jsonResult(listToolsResult{Tools: items})
		},
	}
}

// NewLoadTools 构造原子加载延迟工具的 load_tools 系统元工具；load 须返回去重升序的工具列表。
func NewLoadTools(load func([]string) ([]Tool, *CallError)) Tool {
	definition := LoadToolsDefinition()
	return Function[loadToolsArguments]{
		Name:             definition.Name,
		Description:      definition.Description,
		InputSchema:      definition.InputSchema,
		SkipApproval:     true,
		InitiallyExposed: true,
		PrepareArguments: prepareLoadToolsArguments,
		Execute: func(_ context.Context, args loadToolsArguments, _ Environment) ToolResult {
			loadedTools, callErr := load(args.Names)
			if callErr != nil {
				return callErr.Result()
			}
			listed := make([]ListedTool, 0, len(loadedTools))
			loadedNames := make([]string, 0, len(loadedTools))
			for _, item := range loadedTools {
				itemDef := item.Definition()
				listed = append(listed, ListedTool{
					Name:        itemDef.Name,
					Description: itemDef.Description,
					Delegatable: IsDelegatable(item),
					Loaded:      true,
				})
				if !ExposeInitially(item) {
					loadedNames = append(loadedNames, itemDef.Name)
				}
			}
			result := jsonResult(listToolsResult{Tools: listed})
			if result.Error == nil {
				result.LoadedTools = loadedNames
			}
			return result
		},
	}
}

type listToolsResult struct {
	Tools []ListedTool `json:"tools"`
}

type loadToolsArguments struct {
	Names []string `json:"names"`
}

func prepareLoadToolsArguments(args loadToolsArguments, _ Environment) (loadToolsArguments, *CallError) {
	if len(args.Names) == 0 {
		return args, invalidToolCallError("names", "empty", "names must be a non-empty array.", nil)
	}
	for _, name := range args.Names {
		if strings.TrimSpace(name) == "" {
			return args, invalidToolCallError("names", "invalid", "Each tool name in names must be non-empty.", nil)
		}
	}
	return args, nil
}
