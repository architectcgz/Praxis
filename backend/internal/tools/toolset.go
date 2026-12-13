package tools

import (
	"cmp"
	"fmt"
	"slices"

	"praxis/core"
)

// ToolDescriptor 描述无需运行态执行句柄的只读工具元信息（定义与首轮可见性），供装配保留与预算估算共用。
type ToolDescriptor struct {
	Definition      ToolDefinition
	ExposeInitially bool
}

// ToolCatalog 是不含执行句柄的只读工具目录视图（首轮可见、延迟加载与已加载过滤）。
type ToolCatalog struct {
	Immediate []ToolDefinition
	Deferred  []ToolDefinition
	deferred  map[string]struct{}
}

// FilterLoaded 按当前授权的延迟工具集合过滤历史已加载工具名，返回去重升序列表。
func (c ToolCatalog) FilterLoaded(names []string) []string {
	if len(names) == 0 || len(c.deferred) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if _, ok := c.deferred[name]; !ok {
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

// DescribeToolSet 按授权业务工具与附加只读描述符构造不含执行句柄的只读工具目录视图。
func DescribeToolSet(business []Tool, extra []ToolDescriptor) ToolCatalog {
	byName := make(map[string]ToolDescriptor, len(business)+len(extra))
	for _, item := range business {
		definition := item.Definition()
		byName[definition.Name] = ToolDescriptor{
			Definition:      definition,
			ExposeInitially: ExposeInitially(item),
		}
	}
	for _, descriptor := range extra {
		byName[descriptor.Definition.Name] = descriptor
	}
	sorted := make([]ToolDescriptor, 0, len(byName))
	for _, descriptor := range byName {
		sorted = append(sorted, descriptor)
	}
	slices.SortFunc(sorted, func(left, right ToolDescriptor) int {
		return cmp.Compare(left.Definition.Name, right.Definition.Name)
	})
	return buildToolCatalog(sorted)
}

func buildToolCatalog(sorted []ToolDescriptor) ToolCatalog {
	immediate := make([]ToolDefinition, 0, len(sorted)+2)
	deferred := make([]ToolDefinition, 0)
	deferredSet := make(map[string]struct{})
	for _, descriptor := range sorted {
		if descriptor.ExposeInitially {
			immediate = append(immediate, descriptor.Definition)
			continue
		}
		deferred = append(deferred, descriptor.Definition)
		deferredSet[descriptor.Definition.Name] = struct{}{}
	}
	if len(deferred) > 0 {
		immediate = append(immediate, ListToolsDefinition(), LoadToolsDefinition())
		slices.SortFunc(immediate, func(left, right ToolDefinition) int {
			return cmp.Compare(left.Name, right.Name)
		})
	}
	return ToolCatalog{
		Immediate: immediate,
		Deferred:  deferred,
		deferred:  deferredSet,
	}
}

// ToolSet 维护单个 Agent 在一次 Run 中冻结的授权工具集，构造完成后完全只读无锁并发共享。
// 当授权集中存在至少 1 个延迟加载工具时，自动纳入 list_tools 与 load_tools 系统元工具。
type ToolSet struct {
	all      []Tool
	byName   map[string]Tool
	catalog  ToolCatalog
	loadTool Tool
}

// NewToolSet 按传入的授权工具构造冻结工具集；自动去重并按名称升序冻结目录视图。
func NewToolSet(authorized []Tool) *ToolSet {
	byName := make(map[string]Tool, len(authorized))
	for _, item := range authorized {
		byName[item.Definition().Name] = item
	}

	all := make([]Tool, 0, len(byName))
	for _, item := range byName {
		all = append(all, item)
	}
	slices.SortFunc(all, func(left, right Tool) int {
		return cmp.Compare(left.Definition().Name, right.Definition().Name)
	})

	descriptors := make([]ToolDescriptor, len(all))
	for index, item := range all {
		descriptors[index] = ToolDescriptor{
			Definition:      item.Definition(),
			ExposeInitially: ExposeInitially(item),
		}
	}
	set := &ToolSet{
		all:     all,
		byName:  byName,
		catalog: buildToolCatalog(descriptors),
	}
	if len(set.catalog.Deferred) > 0 {
		set.loadTool = newLoadTools(set.loadDeferred)
	}
	return set
}

// Immediate 返回首轮直接向模型暴露的工具定义（存在延迟工具时自动包含 list_tools 与 load_tools）。
// 返回切片为冻结只读视图，调用方不得原地修改。
func (s *ToolSet) Immediate() []ToolDefinition {
	return s.catalog.Immediate
}

// Deferred 返回本授权集内需要经 load_tools 按需加载的工具定义列表。
// 返回切片为冻结只读视图，调用方不得原地修改。
func (s *ToolSet) Deferred() []ToolDefinition {
	return s.catalog.Deferred
}

// FilterLoaded 按当前授权的延迟工具集合过滤历史已加载工具名，返回去重升序列表。
func (s *ToolSet) FilterLoaded(names []string) []string {
	return s.catalog.FilterLoaded(names)
}

// Resolve 按工具名与当前轮次已加载延迟列表解析可用工具实例。
// 不可用时按当前授权集上下文返回精准的 tool_not_available 错误，避免在无发现工具上下文中误导调用 list_tools。
func (s *ToolSet) Resolve(name string, loaded []string) (Tool, *CallError) {
	if len(s.catalog.Deferred) > 0 {
		switch name {
		case ToolNameListTools:
			return newListTools(func() []listedTool {
				return s.listCatalog(loaded)
			}), nil
		case ToolNameLoadTools:
			return s.loadTool, nil
		}
	}
	item, ok := s.byName[name]
	if !ok {
		if len(s.catalog.Deferred) > 0 {
			return nil, toolNotAvailableError(
				"",
				"The requested tool is unavailable in this request. Use list_tools to inspect authorized tools.",
				nil,
			)
		}
		return nil, toolNotAvailableError(
			"",
			"The requested tool is unavailable in this context.",
			nil,
		)
	}
	if ExposeInitially(item) || slices.Contains(loaded, name) {
		return item, nil
	}
	return nil, toolNotAvailableError(
		"not_loaded",
		"The requested deferred tool is not loaded in this request. "+
			"Use load_tools to load it for the next request.",
		nil,
	)
}

// ValidateDelegation 校验子代理最小只读免审批委派子集，去重并按名称升序返回共享工具实例。
func (s *ToolSet) ValidateDelegation(names []string) ([]Tool, *CallError) {
	selected := make(map[string]Tool, len(names))
	for _, name := range names {
		item, ok := s.byName[name]
		if !ok {
			return nil, toolNotAvailableError(
				"unauthorized",
				"One or more requested tools are outside the current authorization. "+
					"Use list_tools to inspect available tools.",
				fmt.Errorf("tool %q is outside parent authorization", name),
			)
		}
		if !IsDelegatable(item) {
			return nil, toolNotAvailableError(
				"unauthorized",
				"One or more requested tools cannot be delegated to a subagent. "+
					"Only read-only, approval-free delegatable tools are allowed.",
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

func (s *ToolSet) listCatalog(loaded []string) []listedTool {
	loadedSet := make(map[string]struct{}, len(loaded))
	for _, name := range loaded {
		loadedSet[name] = struct{}{}
	}
	items := make([]listedTool, 0, len(s.all))
	for _, tool := range s.all {
		definition := tool.Definition()
		_, isLoaded := loadedSet[definition.Name]
		items = append(items, listedTool{
			Name:        definition.Name,
			Description: definition.Description,
			Delegatable: IsDelegatable(tool),
			Loaded:      ExposeInitially(tool) || isLoaded,
		})
	}
	return items
}

// loadDeferred 整批原子校验请求加载的工具名称；存在任一越权或未授权工具时整体拒绝。
func (s *ToolSet) loadDeferred(names []string) ([]Tool, *CallError) {
	selected := make(map[string]Tool, len(names))
	for _, name := range names {
		item, ok := s.byName[name]
		if !ok {
			return nil, toolNotAvailableError(
				"unauthorized",
				"One or more requested tools are not available in this authorization. "+
					"Use list_tools to inspect authorized tools.",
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
	selected := make([]Tool, 0)
	for _, name := range registry.ConfigurableToolNames() {
		if !enabled[name] {
			continue
		}
		item := registry.tools[name].tool
		if !AppliesToRole(item, role) {
			continue
		}
		selected = append(selected, item)
	}
	return selected
}
