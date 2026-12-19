package core

import (
	"slices"
	"strings"
)

// AgentPrimaryID 是必需存在的主伴侣智能体标识。
const AgentPrimaryID = "primary"

// ToolFilter 声明单个智能体对内置工具与外部工具的白名单/黑名单过滤规则。
type ToolFilter struct {
	Allow []string `json:"allow,omitempty" yaml:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty" yaml:"deny,omitempty"`
}

// SkillMode 控制智能体绑定技能的默认集合范围。
type SkillMode string

const (
	SkillModeAll       SkillMode = "all"
	SkillModeAllowlist SkillMode = "allowlist"
	SkillModeNone      SkillMode = "none"
)

// Valid 判断技能绑定模式是否为受支持枚举值。
func (m SkillMode) Valid() bool {
	switch m {
	case SkillModeAll, SkillModeAllowlist, SkillModeNone:
		return true
	default:
		return false
	}
}

// SkillFilter 声明单个智能体可见的 SKILL 过滤规则。
type SkillFilter struct {
	Mode    SkillMode `json:"mode,omitempty" yaml:"mode,omitempty"`
	Include []string  `json:"include,omitempty" yaml:"include,omitempty"`
	Exclude []string  `json:"exclude,omitempty" yaml:"exclude,omitempty"`
}

// AgentDefinition 描述从 agents/<id>/AGENT.md 加载完成的只读智能体人设与能力绑定。
type AgentDefinition struct {
	ID             string      `json:"id"`
	Name           string      `json:"name"`
	Description    string      `json:"description,omitempty"`
	Aliases        []string    `json:"aliases,omitempty"`
	Instructions   string      `json:"instructions"`
	Model          string      `json:"model,omitempty"`
	ReasoningLevel string      `json:"reasoningLevel,omitempty"`
	Tools          ToolFilter  `json:"tools,omitzero"`
	MCPServers     []string    `json:"mcpServers,omitempty"`
	Skills         SkillFilter `json:"skills,omitzero"`
}

// AgentDefinitions 保存加载期冻结的不可变智能体集合及索引。
type AgentDefinitions struct {
	all     []AgentDefinition
	byID    map[string]AgentDefinition
	byAlias map[string]string
}

// NewAgentDefinitions 按输入顺序构造不可变智能体集合并建立名称/别名索引。
func NewAgentDefinitions(all []AgentDefinition) AgentDefinitions {
	cloned := slices.Clone(all)
	byID := make(map[string]AgentDefinition, len(cloned))
	byAlias := make(map[string]string, len(cloned)*2)
	for _, def := range cloned {
		byID[def.ID] = def
		registerAlias(byAlias, def.ID, def.ID)
		registerAlias(byAlias, def.Name, def.ID)
		for _, alias := range def.Aliases {
			registerAlias(byAlias, alias, def.ID)
		}
	}
	return AgentDefinitions{
		all:     cloned,
		byID:    byID,
		byAlias: byAlias,
	}
}

func registerAlias(index map[string]string, key, agentID string) {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == "" {
		return
	}
	if _, exists := index[norm]; !exists {
		index[norm] = agentID
	}
}

// All 返回按定义顺序排列的全部只读智能体切片；调用方不得原地修改返回值。
func (d AgentDefinitions) All() []AgentDefinition {
	return d.all
}

// Len 返回已加载智能体总数。
func (d AgentDefinitions) Len() int {
	return len(d.all)
}

// Primary 返回主伴侣智能体定义；不存在时返回零值。
func (d AgentDefinitions) Primary() AgentDefinition {
	return d.byID[AgentPrimaryID]
}

// Get 按精确 ID 查找智能体定义。
func (d AgentDefinitions) Get(id string) (AgentDefinition, bool) {
	def, ok := d.byID[id]
	return def, ok
}

// MatchNameOrAlias 按 ID、显示名或别名（忽略大小写）匹配智能体定义，用于群聊 @ 路由。
func (d AgentDefinitions) MatchNameOrAlias(token string) (AgentDefinition, bool) {
	norm := strings.ToLower(strings.TrimSpace(token))
	if norm == "" {
		return AgentDefinition{}, false
	}
	id, ok := d.byAlias[norm]
	if !ok {
		return AgentDefinition{}, false
	}
	def, ok := d.byID[id]
	return def, ok
}
