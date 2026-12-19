package tools

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"praxis/core"
)

// ToolRegistry 管理全进程共享的业务工具目录：内置工具在启动期一次性注册且不可覆盖；
// 外部工具源（如 MCP Server）按来源标识分槽整组原子替换，每次 Run 通过 ToolsForRole 获取一致快照。
type ToolRegistry struct {
	mu        sync.Mutex
	builtins  map[string]Tool
	externals map[string][]Tool
}

// NewRegistry 创建空工具注册表，具体工具由装配层与外部工具管理器注册。
func NewRegistry() *ToolRegistry {
	return &ToolRegistry{
		builtins:  make(map[string]Tool),
		externals: make(map[string][]Tool),
	}
}

// Register 注册内置业务工具；重名属编码期编程错误，直接 panic。
func (r *ToolRegistry) Register(candidate Tool) {
	name := candidate.Definition().Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.builtins[name]; exists {
		panic(fmt.Sprintf("tool %q is already registered", name))
	}
	r.builtins[name] = candidate
}

// ReplaceSource 按外部工具源整组原子替换工具快照；items 为空时清空该来源槽位。
// 与内置工具重名的外部项会被跳过并记诊断告警，绝不覆盖内置工具。
func (r *ToolRegistry) ReplaceSource(source string, items []Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(items) == 0 {
		delete(r.externals, source)
		return
	}

	dedup := make(map[string]Tool, len(items))
	for _, item := range items {
		name := item.Definition().Name
		if _, conflict := r.builtins[name]; conflict {
			slog.Warn("external tool conflicts with builtin tool; skipping", "source", source, "tool", name)
			continue
		}
		dedup[name] = item
	}
	if len(dedup) == 0 {
		delete(r.externals, source)
		return
	}

	snapshot := make([]Tool, 0, len(dedup))
	for _, item := range dedup {
		snapshot = append(snapshot, item)
	}
	slices.SortFunc(snapshot, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})
	r.externals[source] = snapshot
}

// ToolsForRole 按名称升序返回适用于指定 Agent 角色的已注册业务工具快照。
func (r *ToolRegistry) ToolsForRole(role core.AgentRole) []Tool {
	r.mu.Lock()
	defer r.mu.Unlock()

	byName := make(map[string]Tool, len(r.builtins))
	for name, item := range r.builtins {
		if AppliesToRole(item, role) {
			byName[name] = item
		}
	}

	if len(r.externals) > 0 {
		sources := make([]string, 0, len(r.externals))
		for source := range r.externals {
			sources = append(sources, source)
		}
		slices.Sort(sources)
		for _, source := range sources {
			for _, item := range r.externals[source] {
				if !AppliesToRole(item, role) {
					continue
				}
				name := item.Definition().Name
				if _, exists := byName[name]; exists {
					continue
				}
				byName[name] = item
			}
		}
	}

	selected := make([]Tool, 0, len(byName))
	for _, item := range byName {
		selected = append(selected, item)
	}
	slices.SortFunc(selected, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})
	return selected
}
