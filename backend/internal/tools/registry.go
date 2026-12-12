package tools

import (
	"fmt"
	"slices"
	"strings"

	"praxis/core"
)

// ToolRegistry 在启动装配期注册全部业务工具与系统内置工具，装配完成后冻结只读共享。
// 同时实现 config.ToolRegistryView，供配置边界校验 tools.json。
type ToolRegistry struct {
	tools map[string]registeredTool
}

type registeredTool struct {
	tool       Tool
	definition ToolDefinition
	kind       ToolKind
}

// NewRegistry 创建空工具注册表，具体工具由装配层注册。
func NewRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]registeredTool)}
}

// Register 注册可在 tools.json 中启停的可配置业务工具。
func (r *ToolRegistry) Register(candidate Tool) error {
	return r.register(candidate, BusinessTool)
}

// RegisterSystem 注册不可在 tools.json 禁用的系统内置工具。
func (r *ToolRegistry) RegisterSystem(candidate Tool) error {
	return r.register(candidate, SystemTool)
}

// ReserveSystem 仅保留系统内置工具名称与只读定义（如 list_tools / load_tools），运行期按工具集绑定。
func (r *ToolRegistry) ReserveSystem(definition ToolDefinition) error {
	return r.registerDefinition(definition, nil, SystemTool)
}

func (r *ToolRegistry) register(candidate Tool, kind ToolKind) error {
	return r.registerDefinition(candidate.Definition(), candidate, kind)
}

func (r *ToolRegistry) registerDefinition(definition ToolDefinition, candidate Tool, kind ToolKind) error {
	if _, exists := r.tools[definition.Name]; exists {
		return fmt.Errorf("tool %q is already registered", definition.Name)
	}
	r.tools[definition.Name] = registeredTool{
		tool:       candidate,
		definition: definition,
		kind:       kind,
	}
	return nil
}

// Get 按名称查找已绑定实现的工具；仅保留名称的系统元工具返回 false。
func (r *ToolRegistry) Get(name string) (Tool, bool) {
	registered, ok := r.tools[name]
	return registered.tool, ok && registered.tool != nil
}

// Kind 返回已注册工具的分类（业务工具或系统内置工具）。
func (r *ToolRegistry) Kind(name string) (ToolKind, bool) {
	registered, ok := r.tools[name]
	return registered.kind, ok
}

// IsSystemTool 判断指定工具名是否已注册为不可配置的系统内置工具。
func (r *ToolRegistry) IsSystemTool(name string) bool {
	kind, ok := r.Kind(name)
	return ok && kind == SystemTool
}

func (r *ToolRegistry) list() []ToolDefinition {
	definitions := make([]ToolDefinition, 0, len(r.tools))
	for _, candidate := range r.tools {
		definitions = append(definitions, candidate.definition)
	}
	slices.SortFunc(definitions, func(left, right ToolDefinition) int {
		return strings.Compare(left.Name, right.Name)
	})
	return definitions
}

// ConfigurableTools 按名称升序返回全部可在 tools.json 配置启停的业务工具定义。
func (r *ToolRegistry) ConfigurableTools() []ToolDefinition {
	return slices.DeleteFunc(r.list(), func(definition ToolDefinition) bool {
		return r.tools[definition.Name].kind == SystemTool
	})
}

// ConfigurableToolNames 按名称升序返回全部可配置业务工具名称，供配置加载边界使用。
func (r *ToolRegistry) ConfigurableToolNames() []string {
	definitions := r.ConfigurableTools()
	names := make([]string, len(definitions))
	for index, definition := range definitions {
		names[index] = definition.Name
	}
	return names
}

// SystemTools 按名称升序返回适用于指定角色且已绑定实现的系统内置工具。
func (r *ToolRegistry) SystemTools(role core.AgentRole) []Tool {
	result := make([]Tool, 0)
	for _, definition := range r.list() {
		candidate := r.tools[definition.Name]
		if candidate.kind != SystemTool || candidate.tool == nil {
			continue
		}
		if !AppliesToRole(candidate.tool, role) {
			continue
		}
		result = append(result, candidate.tool)
	}
	return result
}
