package core

// AgentState 表示单个 Agent 的对外运行状态。
type AgentState string

const (
	AgentIdle        AgentState = "idle"
	AgentExecuting   AgentState = "executing"
	AgentWaiting     AgentState = "waiting"
	AgentInterrupted AgentState = "interrupted"
	AgentFailed      AgentState = "failed"
)

// AgentRole 标识 Agent 在会话中的角色定位。
type AgentRole string

const (
	AgentRolePrimary  AgentRole = "primary"
	AgentRoleSubagent AgentRole = "subagent"
)

// 内置必需的 Agent 定义标识常量。
const (
	AgentDefinitionPrimary  = "primary"
	AgentDefinitionDelegate = "delegate"
)

// AgentDefinition 描述可跨会话复用的 Agent 角色定义（来自 AGENT.md）。
type AgentDefinition struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Instructions string `json:"instructions"`
}

// AgentDefinitions 保存启动期加载完成的不可变 Agent 定义集合及其顺序。
type AgentDefinitions struct {
	all  []AgentDefinition
	byID map[string]AgentDefinition
}

// NewAgentDefinitions 按输入顺序构造不可变 Agent 定义集合。
func NewAgentDefinitions(all []AgentDefinition) AgentDefinitions {
	definitions := AgentDefinitions{
		all:  all,
		byID: make(map[string]AgentDefinition, len(all)),
	}
	for _, definition := range all {
		definitions.byID[definition.ID] = definition
	}
	return definitions
}

// Primary 返回主代理定义；不存在时返回零值。
func (d AgentDefinitions) Primary() AgentDefinition {
	return d.byID[AgentDefinitionPrimary]
}

// Delegate 返回默认委派子代理定义；不存在时返回零值。
func (d AgentDefinitions) Delegate() AgentDefinition {
	return d.byID[AgentDefinitionDelegate]
}

// Get 按定义标识查询 Agent 定义。
func (d AgentDefinitions) Get(id string) (AgentDefinition, bool) {
	definition, ok := d.byID[id]
	return definition, ok
}

// Delegatable 返回可用于子代理委派的全部定义（排除 primary）。
func (d AgentDefinitions) Delegatable() []AgentDefinition {
	definitions := make([]AgentDefinition, 0, len(d.all))
	for _, definition := range d.all {
		if definition.ID != AgentDefinitionPrimary {
			definitions = append(definitions, definition)
		}
	}
	return definitions
}

// DelegatableByID 按定义标识查询可委派子代理定义（拒绝 primary）。
func (d AgentDefinitions) DelegatableByID(id string) (AgentDefinition, bool) {
	definition, ok := d.byID[id]
	if !ok || definition.ID == AgentDefinitionPrimary {
		return AgentDefinition{}, false
	}
	return definition, true
}

// AgentSummary 描述打开会话时的只读 Agent 摘要快照。
type AgentSummary struct {
	ID          string        `json:"id"`
	Header      HistoryHeader `json:"header"`
	HasHistory  bool          `json:"hasHistory"`
	LastOutcome RunOutcome    `json:"lastOutcome,omitempty"`
	Totals      AgentTotals   `json:"totals"`
}
