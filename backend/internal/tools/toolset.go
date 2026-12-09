package tools

import (
	"cmp"
	"fmt"
	"slices"

	"praxis/core"
)

// ToolSet 维护单个 Agent 在一次 Run 中冻结的授权工具集，构造完成后完全只读无锁并发共享。
// 当授权集中存在至少 1 个延迟加载工具时，自动纳入 list_tools 与 load_tools 系统元工具。
type ToolSet struct {
	all            []Tool
	byName         map[string]Tool
	immediate      []ToolDefinition
	deferred       []ToolDefinition
	deferredByName map[string]Tool
	loadTool       Tool
}

// NewToolSet 按传入的授权工具构造冻结工具集；自动去重并按名称升序冻结目录视图。
func NewToolSet(authorized []Tool) *ToolSet {
	byName := make(map[string]Tool, len(authorized))
	for _, item := range authorized {
		if item == nil {
			continue
		}
		name := item.Definition().Name
		// list_tools / load_tools 的暴露由延迟工具集合自动决定，不由外部重复传入。
		if name == ToolNameListTools || name == ToolNameLoadTools {
			continue
		}
		byName[name] = item
	}

	all := make([]Tool, 0, len(byName))
	for _, item := range byName {
		all = append(all, item)
	}
	slices.SortFunc(all, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})

	immediate := make([]ToolDefinition, 0, len(all)+2)
	deferred := make([]ToolDefinition, 0)
	deferredByName := make(map[string]Tool)
	for _, item := range all {
		definition := item.Definition()
		if ExposeInitially(item) {
			immediate = append(immediate, definition)
			continue
		}
		deferred = append(deferred, definition)
		deferredByName[definition.Name] = item
	}

	set := &ToolSet{
		all:            all,
		byName:         byName,
		immediate:      immediate,
		deferred:       deferred,
		deferredByName: deferredByName,
	}
	if len(deferred) > 0 {
		set.immediate = append(set.immediate, ListToolsDefinition(), LoadToolsDefinition())
		slices.SortFunc(set.immediate, func(left, right ToolDefinition) int {
			return cmp.Compare(left.Name, right.Name)
		})
		set.loadTool = NewLoadTools(set.loadDeferred)
	}
	return set
}

// Tools 返回本授权集内全部业务与系统工具实例（按名称升序，不含自动挂载的发现元工具）。
// 返回切片为冻结只读视图，调用方不得原地修改。
func (s *ToolSet) Tools() []Tool {
	if s == nil {
		return nil
	}
	return s.all
}

// Immediate 返回首轮直接向模型暴露的工具定义（存在延迟工具时自动包含 list_tools 与 load_tools）。
// 返回切片为冻结只读视图，调用方不得原地修改。
func (s *ToolSet) Immediate() []ToolDefinition {
	if s == nil {
		return nil
	}
	return s.immediate
}

// Deferred 返回本授权集内需要经 load_tools 按需加载的工具定义列表。
// 返回切片为冻结只读视图，调用方不得原地修改。
func (s *ToolSet) Deferred() []ToolDefinition {
	if s == nil {
		return nil
	}
	return s.deferred
}

// FilterLoaded 按当前授权的延迟工具集合过滤历史已加载工具名，返回去重升序列表。
func (s *ToolSet) FilterLoaded(names []string) []string {
	if s == nil || len(names) == 0 || len(s.deferredByName) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if _, ok := s.deferredByName[name]; !ok {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		seen[name] = struct{}{}
		filtered = append(filtered, name)
	}
	slices.Sort(filtered)
	return filtered
}

// Resolve 按工具名与当前轮次已加载延迟列表解析可用工具实例；未授权、已禁用或未加载返回 nil。
func (s *ToolSet) Resolve(name string, loaded []string) Tool {
	if s == nil || name == "" {
		return nil
	}
	if len(s.deferred) > 0 {
		switch name {
		case ToolNameListTools:
			snapshot := slices.Clone(loaded)
			return NewListTools(func() []ListedTool {
				return s.listCatalog(snapshot)
			})
		case ToolNameLoadTools:
			return s.loadTool
		}
	}
	item, ok := s.byName[name]
	if !ok {
		return nil
	}
	if ExposeInitially(item) {
		return item
	}
	if slices.Contains(loaded, name) {
		return item
	}
	return nil
}

// IsAuthorizedDeferred 判断名称是否属于当前授权集内尚未加载的延迟工具，供调用方区分拒绝原因。
func (s *ToolSet) IsAuthorizedDeferred(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.deferredByName[name]
	return ok
}

// ValidateDelegation 校验子代理最小只读免审批委派子集，去重并按名称升序返回共享工具实例。
func (s *ToolSet) ValidateDelegation(names []string) ([]Tool, error) {
	if s == nil {
		return nil, toolNotAvailableError("unauthorized", fmt.Errorf("tool set is empty"))
	}
	selected := make(map[string]Tool, len(names))
	for _, name := range names {
		item, ok := s.byName[name]
		if !ok {
			return nil, toolNotAvailableError(
				"unauthorized",
				fmt.Errorf("tool %q is outside parent authorization", name),
			)
		}
		if !IsDelegatable(item) {
			return nil, toolNotAvailableError(
				"unauthorized",
				fmt.Errorf("tool %q cannot be delegated to subagent", name),
			)
		}
		selected[name] = item
	}
	result := make([]Tool, 0, len(selected))
	for _, item := range selected {
		result = append(result, item)
	}
	slices.SortFunc(result, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})
	return result, nil
}

func (s *ToolSet) listCatalog(loaded []string) []ListedTool {
	loadedSet := make(map[string]struct{}, len(loaded))
	for _, name := range loaded {
		loadedSet[name] = struct{}{}
	}
	items := make([]ListedTool, 0, len(s.all))
	for _, tool := range s.all {
		definition := tool.Definition()
		_, isLoaded := loadedSet[definition.Name]
		items = append(items, ListedTool{
			Name:        definition.Name,
			Description: definition.Description,
			Delegatable: IsDelegatable(tool),
			Loaded:      ExposeInitially(tool) || isLoaded,
		})
	}
	return items
}

// loadDeferred 整批原子校验请求加载的工具名称；存在任一越权或未授权工具时整体拒绝。
func (s *ToolSet) loadDeferred(names []string) ([]Tool, error) {
	selected := make(map[string]Tool, len(names))
	for _, name := range names {
		item, ok := s.byName[name]
		if !ok {
			return nil, toolNotAvailableError(
				"unauthorized",
				fmt.Errorf("tool %q is not available in current authorization", name),
			)
		}
		selected[name] = item
	}
	result := make([]Tool, 0, len(selected))
	for _, item := range selected {
		result = append(result, item)
	}
	slices.SortFunc(result, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})
	return result, nil
}

// EnabledBusinessTools 按启用配置与 Agent 角色从注册表筛选授权业务工具列表。
func EnabledBusinessTools(
	registry *ToolRegistry,
	enabled map[string]bool,
	role core.AgentRole,
) []Tool {
	if registry == nil {
		return nil
	}
	selected := make([]Tool, 0)
	for _, definition := range registry.ConfigurableTools() {
		if !enabled[definition.Name] {
			continue
		}
		item, ok := registry.Get(definition.Name)
		if !ok || !AppliesToRole(item, role) {
			continue
		}
		selected = append(selected, item)
	}
	return selected
}
