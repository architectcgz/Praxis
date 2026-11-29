package tools

import (
	"context"
	"errors"
)

type ListedTool struct {
	Name        ToolName `json:"name"`
	Description string   `json:"description"`
	Delegatable bool     `json:"delegatable"`
	Loaded      bool     `json:"loaded"`
}

func ListToolsDefinition() ToolDefinition {
	return ToolDefinition{
		Name:        ListToolsName,
		Description: "列出本次执行获准使用的工具目录，包含名称、用途、delegatable 和 loaded。loaded 为 false 的工具需先通过 load_tools 加载后才可在后续轮次调用；delegatable 表示该工具可授权给子代理。",
		InputSchema: []byte(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func LoadToolsDefinition() ToolDefinition {
	return ToolDefinition{
		Name:        LoadToolsName,
		Description: "按名称加载本次执行获准使用的延迟工具。传入非空工具名称数组，加载成功后从下一轮开始可直接调用。可先通过 list_tools 查看可用工具名称。",
		InputSchema: []byte(`{"type":"object","properties":{"names":{"type":"array","minItems":1,"items":{"type":"string"},"description":"要加载的延迟工具名称列表"}},"required":["names"],"additionalProperties":false}`),
	}
}

func NewListTools(list func() []ListedTool) Tool {
	definition := ListToolsDefinition()
	return Function[struct{}]{
		Name:               definition.Name,
		Description:        definition.Description,
		InputSchema:        definition.InputSchema,
		IsReadOnly:         true,
		SkipApproval:       true,
		DisallowDelegation: true,
		Execute: func(_ context.Context, _ struct{}, _ Environment) (ToolResult, error) {
			return JSONResult(listResult{Tools: list()}, nil)
		},
	}
}

// NewLoadTools 要求 load 返回按名称去重、排序后的工具。
func NewLoadTools(load func([]ToolName) ([]Tool, error)) Tool {
	definition := LoadToolsDefinition()
	return Function[loadArguments]{
		Name:               definition.Name,
		Description:        definition.Description,
		InputSchema:        definition.InputSchema,
		SkipApproval:       true,
		DisallowDelegation: true,
		PrepareArguments:   prepareLoadArguments,
		Execute: func(_ context.Context, args loadArguments, _ Environment) (ToolResult, error) {
			loadedTools, err := load(args.Names)
			if err != nil {
				return ToolResult{}, err
			}
			listed := make([]ListedTool, 0, len(loadedTools))
			var loaded []ToolName
			for _, tool := range loadedTools {
				definition := tool.Definition()
				listed = append(listed, ListedTool{
					Name:        definition.Name,
					Description: definition.Description,
					Delegatable: IsDelegatable(tool),
					Loaded:      true,
				})
				if !ExposeInitially(tool) {
					loaded = append(loaded, definition.Name)
				}
			}
			result, err := JSONResult(listResult{Tools: listed}, nil)
			if err != nil {
				return ToolResult{}, err
			}
			result.LoadedTools = loaded
			return result, nil
		},
	}
}

type listResult struct {
	Tools []ListedTool `json:"tools"`
}

type loadArguments struct {
	Names []ToolName `json:"names"`
}

func prepareLoadArguments(args loadArguments) (loadArguments, error) {
	if len(args.Names) == 0 {
		return args, errors.New("names must be a non-empty array")
	}
	for _, name := range args.Names {
		if name == "" {
			return args, errors.New("tool name must not be empty")
		}
	}
	return args, nil
}
