package tools

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

// ToolSet 是发布后只读的授权工具集合，提供排序枚举与委派校验。
type ToolSet struct {
	tools map[ToolName]Tool
}

// NewToolSet 接管工具集合；调用方发布后不得修改传入的 map。
func NewToolSet(values map[ToolName]Tool) *ToolSet { return &ToolSet{tools: values} }

// Tools 按名称排序返回工具实例，返回的切片独立，工具实例仍为只读共享内容。
func (s *ToolSet) Tools() []Tool {
	return slices.SortedFunc(maps.Values(s.tools), func(a, b Tool) int {
		return cmp.Compare(a.Definition().Name, b.Definition().Name)
	})
}

// ValidateDelegation 校验授权范围与委派能力，去重并按名称排序返回共享的只读工具实例。
func (s *ToolSet) ValidateDelegation(names []ToolName) ([]Tool, error) {
	selected := make(map[ToolName]Tool, len(names))
	for _, name := range names {
		value, ok := s.tools[name]
		if !ok {
			return nil, fmt.Errorf("tool %s is outside the parent authorization", name)
		}
		if !IsDelegatable(value) {
			return nil, fmt.Errorf("tool %s cannot be delegated", name)
		}
		selected[name] = value
	}
	return slices.SortedFunc(maps.Values(selected), func(a, b Tool) int {
		return cmp.Compare(a.Definition().Name, b.Definition().Name)
	}), nil
}
