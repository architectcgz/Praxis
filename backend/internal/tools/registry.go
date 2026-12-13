package tools

import (
	"fmt"
	"slices"
)

// toolKind 在注册与配置边界区分可配置业务工具与不可配置系统内置工具。
type toolKind uint8

const (
	businessTool toolKind = iota
	systemTool
)

// ToolRegistry 在启动装配期注册全部业务工具并保留系统内置工具名，装配完成后冻结只读共享。
// 同时实现 config.ToolRegistryView，供配置边界校验 tools.json。
type ToolRegistry struct {
	tools map[string]registeredTool
}

type registeredTool struct {
	tool       Tool
	definition ToolDefinition
	kind       toolKind
}

// NewRegistry 创建空工具注册表，具体工具由装配层注册。
func NewRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]registeredTool)}
}

// Register 注册可在 tools.json 中启停的可配置业务工具；重名属编码期编程错误，直接 panic。
func (r *ToolRegistry) Register(candidate Tool) {
	r.registerDefinition(candidate.Definition(), candidate, businessTool)
}

// ReserveSystem 仅保留系统内置工具名称与只读定义（如 list_tools / load_tools 及主子协作工具），
// 运行期按 ToolSet 绑定；重名属编码期编程错误，直接 panic。
func (r *ToolRegistry) ReserveSystem(definition ToolDefinition) {
	r.registerDefinition(definition, nil, systemTool)
}

func (r *ToolRegistry) registerDefinition(definition ToolDefinition, candidate Tool, kind toolKind) {
	if _, exists := r.tools[definition.Name]; exists {
		panic(fmt.Sprintf("tool %q is already registered", definition.Name))
	}
	r.tools[definition.Name] = registeredTool{
		tool:       candidate,
		definition: definition,
		kind:       kind,
	}
}

// IsSystemTool 判断指定工具名是否已注册为不可配置的系统内置工具。
func (r *ToolRegistry) IsSystemTool(name string) bool {
	registered, ok := r.tools[name]
	return ok && registered.kind == systemTool
}

// ConfigurableToolNames 按名称升序返回全部可配置业务工具名称，供配置加载边界使用。
func (r *ToolRegistry) ConfigurableToolNames() []string {
	names := make([]string, 0, len(r.tools))
	for name, registered := range r.tools {
		if registered.kind == businessTool {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
