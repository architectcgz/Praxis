package tools

import (
	"cmp"
	"fmt"
	"slices"

	"praxis/core"
)

// ToolRegistry 在启动装配期注册当前宿主机可用的内置业务工具，装配完成后冻结只读共享。
type ToolRegistry struct {
	tools map[string]Tool
}

// NewRegistry 创建空工具注册表，具体工具由装配层注册。
func NewRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]Tool)}
}

// Register 注册内置业务工具；重名属编码期编程错误，直接 panic。
func (r *ToolRegistry) Register(candidate Tool) {
	name := candidate.Definition().Name
	if _, exists := r.tools[name]; exists {
		panic(fmt.Sprintf("tool %q is already registered", name))
	}
	r.tools[name] = candidate
}

// ToolsForRole 按名称升序返回适用于指定 Agent 角色的已注册业务工具列表。
func (r *ToolRegistry) ToolsForRole(role core.AgentRole) []Tool {
	selected := make([]Tool, 0, len(r.tools))
	for _, item := range r.tools {
		if !AppliesToRole(item, role) {
			continue
		}
		selected = append(selected, item)
	}
	slices.SortFunc(selected, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})
	return selected
}
