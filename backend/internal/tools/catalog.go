package tools

import (
	"fmt"
	"slices"
	"strings"
)

// Catalog 同时为模型暴露和执行准入提供装配期解析出的启用工具。
type Catalog struct {
	enabled map[ToolName]Tool
}

// NewCatalog 接管启用集合；发布后不再修改。
func NewCatalog(enabled map[ToolName]Tool) *Catalog { return &Catalog{enabled: enabled} }

func (c *Catalog) Get(name ToolName) (Tool, bool) {
	value, ok := c.enabled[name]
	return value, ok
}

func (c *Catalog) List() []ToolDefinition {
	result := make([]ToolDefinition, 0, len(c.enabled))
	for _, value := range c.enabled {
		result = append(result, value.Definition())
	}
	slices.SortFunc(result, func(a, b ToolDefinition) int { return strings.Compare(string(a.Name), string(b.Name)) })
	return result
}

// Restrict 冻结本次委派的工具子集，同一目录用于模型暴露和执行鉴权。
type restrictedCatalog struct {
	registry    ToolCatalog
	names       map[ToolName]bool
	definitions []ToolDefinition
}

func Restrict(parent ToolCatalog, names []ToolName) (ToolCatalog, error) {
	c := &restrictedCatalog{
		registry:    parent,
		names:       make(map[ToolName]bool),
		definitions: make([]ToolDefinition, 0, len(names)),
	}
	for _, name := range names {
		if _, ok := parent.Get(name); !ok {
			return nil, fmt.Errorf("tool %s is outside the parent authorization", name)
		}
		c.names[name] = true
	}
	for _, d := range parent.List() {
		if c.names[d.Name] {
			c.definitions = append(c.definitions, d)
		}
	}
	return c, nil
}
func (c *restrictedCatalog) Get(name ToolName) (Tool, bool) {
	if !c.names[name] {
		return nil, false
	}
	return c.registry.Get(name)
}
func (c *restrictedCatalog) List() []ToolDefinition { return c.definitions }

// ComposeCatalog 组合已经在注册边界校验过的业务工具和系统工具，发布后只读。
func ComposeCatalog(base ToolCatalog, extras ...Tool) ToolCatalog {
	definitions := base.List()
	enabled := make(map[ToolName]Tool, len(definitions)+len(extras))
	for _, definition := range definitions {
		enabled[definition.Name], _ = base.Get(definition.Name)
	}
	for _, value := range extras {
		enabled[value.Definition().Name] = value
	}
	return NewCatalog(enabled)
}
