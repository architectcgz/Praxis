package loop

import (
	"cmp"
	"fmt"
	"maps"
	"praxis/internal/tools"
	"slices"
)

// runTools 在 Run 开始时构建，之后只读；本轮已加载工具通过参数传入。
type runTools struct {
	all       []tools.Tool
	byName    map[tools.ToolName]tools.Tool
	immediate []tools.ToolDefinition
	deferred  []tools.ToolDefinition
}

func newRunTools(authorized []tools.Tool) *runTools {
	available := &runTools{
		all:    slices.Clone(authorized),
		byName: make(map[tools.ToolName]tools.Tool, len(authorized)),
	}
	slices.SortFunc(available.all, func(a, b tools.Tool) int {
		return cmp.Compare(a.Definition().Name, b.Definition().Name)
	})
	for _, tool := range available.all {
		definition := tool.Definition()
		available.byName[definition.Name] = tool
		if tools.ExposeInitially(tool) {
			available.immediate = append(available.immediate, definition)
		} else {
			available.deferred = append(available.deferred, definition)
		}
	}
	if len(available.deferred) > 0 {
		available.immediate = append(available.immediate, tools.ListToolsDefinition(), tools.LoadToolsDefinition())
		slices.SortFunc(available.immediate, func(a, b tools.ToolDefinition) int {
			return cmp.Compare(a.Name, b.Name)
		})
	}
	return available
}

func (t *runTools) loadedTools(names []tools.ToolName) []tools.ToolName {
	var loaded []tools.ToolName
	for _, name := range names {
		if tool, ok := t.byName[name]; ok && !tools.ExposeInitially(tool) {
			loaded = append(loaded, name)
		}
	}
	slices.Sort(loaded)
	return slices.Compact(loaded)
}

func (t *runTools) resolve(name tools.ToolName, loaded []tools.ToolName) (tools.Tool, bool) {
	if len(t.deferred) > 0 {
		switch name {
		case tools.ListToolsName:
			return tools.NewListTools(func() []tools.ListedTool { return t.list(loaded) }), true
		case tools.LoadToolsName:
			return tools.NewLoadTools(t.load), true
		}
	}
	tool, ok := t.byName[name]
	if !ok {
		return nil, false
	}
	if !tools.ExposeInitially(tool) && !slices.Contains(loaded, name) {
		return nil, false
	}
	return tool, true
}

func (t *runTools) isReadOnly(name tools.ToolName, loaded []tools.ToolName) bool {
	value, ok := t.resolve(name, loaded)
	return ok && tools.IsReadOnly(value)
}

func (t *runTools) list(loaded []tools.ToolName) []tools.ListedTool {
	result := make([]tools.ListedTool, 0, len(t.all))
	for _, tool := range t.all {
		definition := tool.Definition()
		result = append(result, tools.ListedTool{
			Name:        definition.Name,
			Description: definition.Description,
			Delegatable: tools.IsDelegatable(tool),
			Loaded:      tools.ExposeInitially(tool) || slices.Contains(loaded, definition.Name),
		})
	}
	return result
}

func (t *runTools) load(names []tools.ToolName) ([]tools.Tool, error) {
	selected := make(map[tools.ToolName]tools.Tool, len(names))
	for _, name := range names {
		tool, ok := t.byName[name]
		if !ok {
			return nil, fmt.Errorf("tool %q is unavailable in this run", name)
		}
		selected[name] = tool
	}
	result := make([]tools.Tool, 0, len(selected))
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		result = append(result, selected[name])
	}
	return result, nil
}
