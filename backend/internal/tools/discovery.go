package tools

import (
	"context"
	"errors"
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
		Description: "列出本次执行获准使用的工具目录，包含名称、用途、delegatable 和 loaded。" +
			"loaded 为 false 的工具需先通过 load_tools 加载后才可在后续轮次调用；" +
			"delegatable 表示该工具满足只读免审批约束，可授权给子代理。",
		InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

// LoadToolsDefinition 返回系统内置元工具 load_tools 的只读定义。
func LoadToolsDefinition() ToolDefinition {
	return ToolDefinition{
		Name: ToolNameLoadTools,
		Description: "按名称原子加载本次执行获准使用的延迟工具。" +
			"传入非空工具名称数组，加载成功后从下一轮开始可直接调用；任一名称不可用时整批拒绝。",
		InputSchema: []byte(
			`{"type":"object","properties":{"names":{"type":"array","minItems":1,` +
				`"items":{"type":"string"},"description":"要加载的延迟工具名称列表"}},` +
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
		Execute: func(_ context.Context, _ struct{}, _ Environment) (ToolResult, error) {
			items := list()
			if items == nil {
				items = []ListedTool{}
			}
			return JSONResult(listToolsResult{Tools: items}, nil)
		},
	}
}

// NewLoadTools 构造原子加载延迟工具的 load_tools 系统元工具；load 须返回去重升序的工具列表。
func NewLoadTools(load func([]string) ([]Tool, error)) Tool {
	definition := LoadToolsDefinition()
	return Function[loadToolsArguments]{
		Name:             definition.Name,
		Description:      definition.Description,
		InputSchema:      definition.InputSchema,
		SkipApproval:     true,
		InitiallyExposed: true,
		PrepareArguments: prepareLoadToolsArguments,
		Execute: func(_ context.Context, args loadToolsArguments, _ Environment) (ToolResult, error) {
			loadedTools, err := load(args.Names)
			if err != nil {
				return ToolResult{}, err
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
			result, err := JSONResult(listToolsResult{Tools: listed}, nil)
			if err != nil {
				return ToolResult{}, err
			}
			result.LoadedTools = loadedNames
			return result, nil
		},
	}
}

type listToolsResult struct {
	Tools []ListedTool `json:"tools"`
}

type loadToolsArguments struct {
	Names []string `json:"names"`
}

func prepareLoadToolsArguments(args loadToolsArguments, _ Environment) (loadToolsArguments, error) {
	if len(args.Names) == 0 {
		return args, invalidToolCallError("names", "empty", errors.New("names must be a non-empty array"))
	}
	for _, name := range args.Names {
		if strings.TrimSpace(name) == "" {
			return args, invalidToolCallError("names", "invalid", errors.New("tool name must not be empty"))
		}
	}
	return args, nil
}
