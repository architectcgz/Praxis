package core

import "time"

// SessionState 表示会话的持久化生命周期状态。
type SessionState string

const (
	SessionActive   SessionState = "active"
	SessionArchived SessionState = "archived"
)

// Valid 判断会话状态是否合法。
func (s SessionState) Valid() bool {
	return s == SessionActive || s == SessionArchived
}

// ApprovalMode 表示主代理高风险工具调用的审批策略。
type ApprovalMode string

const (
	ApprovalAsk    ApprovalMode = "ask"
	ApprovalAuto   ApprovalMode = "auto"
	ApprovalBypass ApprovalMode = "bypass"
)

// Valid 判断审批策略枚举是否合法。
func (m ApprovalMode) Valid() bool {
	return m == ApprovalAsk || m == ApprovalAuto || m == ApprovalBypass
}

// EffectiveApprovalMode 计算会话当前生效的审批模式；会话覆盖为 nil 时继承全局默认模式。
func EffectiveApprovalMode(global ApprovalMode, session *ApprovalMode) ApprovalMode {
	if session != nil {
		return *session
	}
	return global
}

// Session 保存项目下单个会话的持久化元数据（不表达是否已打开）。
type Session struct {
	ID           string        `json:"id"`
	ProjectID    string        `json:"projectId"`
	Title        string        `json:"title"`
	State        SessionState  `json:"state"`
	ApprovalMode *ApprovalMode `json:"approvalMode,omitempty"`
	CreatedAt    time.Time     `json:"createdAt"`
	UpdatedAt    time.Time     `json:"updatedAt"`
}

// SessionList 汇总单页会话元数据列表与可选续页位置。
type SessionList struct {
	Sessions []Session   `json:"sessions"`
	Next     *PageCursor `json:"next,omitempty"`
}

// NewSession 构造处于 active 状态的新会话元数据。
func NewSession(id, projectID, title string, at time.Time) Session {
	now := at.UTC()
	return Session{
		ID:        id,
		ProjectID: projectID,
		Title:     title,
		State:     SessionActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
}
