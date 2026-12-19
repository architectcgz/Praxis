package toolcore

import (
	"cmp"
	"path"
	"slices"
	"strings"
	"sync"

	"praxis/core"
)

// ToolSet 是单次运行期间冻结的扁平工具快照，按确定性顺序排列以维持 Prompt Cache 稳定。
type ToolSet struct {
	tools  []Tool
	defs   []core.ToolDefinition
	names  []string
	byName map[string]Tool
}

// Definitions 返回冻结的工具定义切片；调用方不得原地修改返回值。
func (s *ToolSet) Definitions() []core.ToolDefinition {
	if s == nil {
		return nil
	}
	return s.defs
}

// Lookup 按工具名称查找对应实现。
func (s *ToolSet) Lookup(name string) (Tool, bool) {
	if s == nil {
		return nil, false
	}
	tool, ok := s.byName[name]
	return tool, ok
}

// Names 返回冻结的工具名列表；调用方不得原地修改返回值。
func (s *ToolSet) Names() []string {
	if s == nil {
		return nil
	}
	return s.names
}

// Len 返回快照中包含的工具总数。
func (s *ToolSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.tools)
}

// Tools 返回冻结的只读工具切片；调用方不得原地修改返回值。
func (s *ToolSet) Tools() []Tool {
	if s == nil {
		return nil
	}
	return s.tools
}

// Registry 维护不可变内置工具与按来源动态替换的外部工具（如 mcp:<server>）。
type Registry struct {
	builtins []Tool

	mu      sync.RWMutex
	sources map[string][]Tool
}

// NewRegistry 用冻结排序后的内置工具列表构造工具注册表。
func NewRegistry(builtins []Tool) *Registry {
	sorted := dedupeAndSortTools(builtins)
	return &Registry{
		builtins: sorted,
		sources:  make(map[string][]Tool),
	}
}

// ReplaceSource 原子替换指定外部来源的工具集合；传入空切片时清空该来源槽位。
func (r *Registry) ReplaceSource(source string, tools []Tool) {
	sorted := dedupeAndSortTools(tools)
	r.mu.Lock()
	if len(sorted) == 0 {
		delete(r.sources, source)
	} else {
		r.sources[source] = sorted
	}
	r.mu.Unlock()
}

// SourceNames 返回当前已注册且非空的外部工具来源名称列表（升序）。
func (r *Registry) SourceNames() []string {
	r.mu.RLock()
	names := make([]string, 0, len(r.sources))
	for name := range r.sources {
		names = append(names, name)
	}
	r.mu.RUnlock()
	slices.Sort(names)
	return names
}

// SnapshotForAgent 按智能体定义过滤并冻结单次运行工具集：
// 顺序恒为「内置工具升序 -> 绑定外部工具升序 -> extra 升序」，保障 Prompt Cache 前缀稳定。
func (r *Registry) SnapshotForAgent(def core.AgentDefinition, extra ...Tool) *ToolSet {
	seen := make(map[string]struct{}, len(r.builtins)+len(extra)+8)
	selected := make([]Tool, 0, len(r.builtins)+len(extra))

	for _, tool := range r.builtins {
		name := tool.Definition().Name
		if !allowedByFilter(name, def.Tools) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		selected = append(selected, tool)
	}

	externals := r.collectBoundExternals(def.MCPServers, def.Tools.Deny)
	for _, tool := range externals {
		name := tool.Definition().Name
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		selected = append(selected, tool)
	}

	sortedExtra := dedupeAndSortTools(extra)
	for _, tool := range sortedExtra {
		name := tool.Definition().Name
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		selected = append(selected, tool)
	}

	defs := make([]core.ToolDefinition, len(selected))
	names := make([]string, len(selected))
	byName := make(map[string]Tool, len(selected))
	for i, tool := range selected {
		defItem := tool.Definition()
		defs[i] = defItem
		names[i] = defItem.Name
		byName[defItem.Name] = tool
	}
	return &ToolSet{
		tools:  selected,
		defs:   defs,
		names:  names,
		byName: byName,
	}
}

func (r *Registry) collectBoundExternals(boundServers, denyPatterns []string) []Tool {
	if len(boundServers) == 0 {
		return nil
	}
	allowAll := false
	boundSet := make(map[string]struct{}, len(boundServers)*2)
	for _, raw := range boundServers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if trimmed == "*" {
			allowAll = true
			break
		}
		boundSet[trimmed] = struct{}{}
		if !strings.HasPrefix(trimmed, "mcp:") {
			boundSet["mcp:"+trimmed] = struct{}{}
		}
	}

	r.mu.RLock()
	var collected []Tool
	for source, tools := range r.sources {
		if !allowAll {
			if _, ok := boundSet[source]; !ok {
				continue
			}
		}
		for _, tool := range tools {
			if matchesAnyPattern(tool.Definition().Name, denyPatterns) {
				continue
			}
			collected = append(collected, tool)
		}
	}
	r.mu.RUnlock()

	return dedupeAndSortTools(collected)
}

func dedupeAndSortTools(input []Tool) []Tool {
	if len(input) == 0 {
		return nil
	}
	valid := make([]Tool, 0, len(input))
	for _, tool := range input {
		if tool == nil || tool.Definition().Name == "" {
			continue
		}
		valid = append(valid, tool)
	}
	if len(valid) == 0 {
		return nil
	}
	slices.SortFunc(valid, func(a, b Tool) int {
		return cmp.Compare(a.Definition().Name, b.Definition().Name)
	})
	deduped := valid[:0]
	for _, tool := range valid {
		if len(deduped) > 0 && deduped[len(deduped)-1].Definition().Name == tool.Definition().Name {
			continue
		}
		deduped = append(deduped, tool)
	}
	return slices.Clone(deduped)
}

func allowedByFilter(name string, filter core.ToolFilter) bool {
	if len(filter.Allow) > 0 && !matchesAnyPattern(name, filter.Allow) {
		return false
	}
	if len(filter.Deny) > 0 && matchesAnyPattern(name, filter.Deny) {
		return false
	}
	return true
}

func matchesAnyPattern(name string, patterns []string) bool {
	for _, pattern := range patterns {
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" {
			continue
		}
		if trimmed == "*" || trimmed == name {
			return true
		}
		if matched, err := path.Match(trimmed, name); err == nil && matched {
			return true
		}
	}
	return false
}
