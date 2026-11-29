package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var toolNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)

// ToolRegistry 在装配阶段注册全部工具，发布后只读；可配置性由注册分类确定，委派能力由工具自身声明。
type ToolRegistry struct {
	tools map[ToolName]registeredTool
}

type registeredTool struct {
	tool       Tool
	definition ToolDefinition
	kind       ToolKind
}

// NewToolRegistry 创建空注册表，具体工具由装配入口注册。
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[ToolName]registeredTool)}
}

// Register 注册可在 tools.json 中启停的业务工具，包括外部扩展。
func (r *ToolRegistry) Register(candidate Tool) error {
	return r.register(candidate, BusinessTool)
}

// RegisterSystem 注册不可配置的内置系统工具，与业务工具共用名称空间和校验。
func (r *ToolRegistry) RegisterSystem(candidate Tool) error {
	return r.register(candidate, SystemTool)
}

// ReserveSystem 仅注册系统工具的只读定义并保留名称，执行实现在运行期绑定。
func (r *ToolRegistry) ReserveSystem(definition ToolDefinition) error {
	return r.registerDefinition(definition, nil, SystemTool)
}

func (r *ToolRegistry) register(candidate Tool, kind ToolKind) error {
	if candidate == nil {
		return errors.New("tool registry and tool are required")
	}
	return r.registerDefinition(candidate.Definition(), candidate, kind)
}

func (r *ToolRegistry) registerDefinition(definition ToolDefinition, candidate Tool, kind ToolKind) error {
	if r == nil {
		return errors.New("tool registry is required")
	}
	if !toolNamePattern.MatchString(string(definition.Name)) || definition.Description == "" {
		return errors.New("tool definition is invalid")
	}
	var schema struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(definition.InputSchema, &schema); err != nil {
		return fmt.Errorf("tool %q input schema is invalid: %w", definition.Name, err)
	}
	if schema.Type != "object" {
		return fmt.Errorf("tool %q input schema must describe a JSON object", definition.Name)
	}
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

// Get 根据名称查找工具；注册表不负责决定工具是否可用。
func (r *ToolRegistry) Get(name ToolName) (Tool, bool) {
	registered, ok := r.tools[name]
	return registered.tool, ok && registered.tool != nil
}

func (r *ToolRegistry) Kind(name ToolName) (ToolKind, bool) {
	registered, ok := r.tools[name]
	return registered.kind, ok
}

// List 按名称排序返回所有已注册工具的只读定义，不做权限筛选。
func (r *ToolRegistry) List() []ToolDefinition {
	definitions := make([]ToolDefinition, 0, len(r.tools))
	for _, candidate := range r.tools {
		definitions = append(definitions, candidate.definition)
	}
	slices.SortFunc(definitions, func(left, right ToolDefinition) int {
		return strings.Compare(string(left.Name), string(right.Name))
	})
	return definitions
}

// ConfigurableTools 只返回业务工具，供配置入口解析启用集合。
func (r *ToolRegistry) ConfigurableTools() []ToolDefinition {
	return slices.DeleteFunc(r.List(), func(definition ToolDefinition) bool {
		return r.tools[definition.Name].kind == SystemTool
	})
}

// SystemTools 按名称排序返回指定角色的系统工具，不包含业务工具和仅占位的定义。
func (r *ToolRegistry) SystemTools(role AgentRole) []Tool {
	result := make([]Tool, 0)
	for _, definition := range r.List() {
		candidate := r.tools[definition.Name]
		if candidate.kind != SystemTool || candidate.tool == nil {
			continue
		}
		if policy, ok := candidate.tool.(RolePolicy); ok && !policy.AppliesTo(role) {
			continue
		}
		result = append(result, candidate.tool)
	}
	return result
}
