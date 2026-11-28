package agent

import (
	"praxis/internal/errorcode"
	"praxis/internal/identity"
	"slices"
)

type AgentState string

const (
	AgentIdle        AgentState = "idle"
	AgentExecuting   AgentState = "executing"
	AgentWaiting     AgentState = "waiting"
	AgentInterrupted AgentState = "interrupted"
	AgentFailed      AgentState = "failed"
)

// AgentRole 表示角色类型，不作为 Agent 的名称或实例标识。
type AgentRole string

const (
	RolePrimary  AgentRole = "primary"
	RoleDelegate AgentRole = "delegate"
	RoleAdvisor  AgentRole = "advisor"
	RoleCurator  AgentRole = "curator"
)

// Valid 判断角色类型是否受支持。
func (r AgentRole) Valid() bool {
	switch r {
	case RolePrimary, RoleDelegate, RoleAdvisor, RoleCurator:
		return true
	default:
		return false
	}
}

const (
	DefinitionPrimary  identity.AgentDefinitionID = "primary"
	DefinitionDelegate identity.AgentDefinitionID = "delegate"
)

// AgentDefinition 描述可跨 Session 复用的角色定义；名称仅用于展示，角色与指令来自 AGENT.md。
type AgentDefinition struct {
	ID           identity.AgentDefinitionID
	Name         string
	Role         AgentRole
	Description  string
	Instructions string
}

// AgentDefinitions 保存全部定义及其加载顺序；配置加载边界已确认必需定义存在，发布后只读。
type AgentDefinitions struct {
	all  []AgentDefinition
	byID map[identity.AgentDefinitionID]AgentDefinition
}

func NewDefinitions(all []AgentDefinition) AgentDefinitions {
	definitions := AgentDefinitions{
		all:  slices.Clone(all),
		byID: make(map[identity.AgentDefinitionID]AgentDefinition, len(all)),
	}
	for _, definition := range definitions.all {
		definitions.byID[definition.ID] = definition
	}
	return definitions
}

func (d AgentDefinitions) Primary() AgentDefinition {
	return d.byID[DefinitionPrimary]
}

func (d AgentDefinitions) Delegate() AgentDefinition {
	return d.byID[DefinitionDelegate]
}

func (d AgentDefinitions) Get(id identity.AgentDefinitionID) (AgentDefinition, bool) {
	definition, ok := d.byID[id]
	return definition, ok
}

func (d AgentDefinitions) List() []AgentDefinition {
	return slices.Clone(d.all)
}

func (d AgentDefinitions) Delegatable() []AgentDefinition {
	definitions := make([]AgentDefinition, 0, len(d.all))
	for _, definition := range d.all {
		if definition.ID != DefinitionPrimary && definition.Role != RolePrimary {
			definitions = append(definitions, definition)
		}
	}
	return definitions
}

func (d AgentDefinitions) DelegatableByID(id identity.AgentDefinitionID) (AgentDefinition, bool) {
	definition, ok := d.Get(id)
	if !ok || definition.ID == DefinitionPrimary || definition.Role == RolePrimary {
		return AgentDefinition{}, false
	}
	return definition, true
}

const ErrExecuting errorcode.Code = "agent.executing"
