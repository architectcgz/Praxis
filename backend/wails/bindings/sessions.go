package bindings

import (
	"cmp"
	"context"
	"time"

	"praxis/core"
	"praxis/sdk"
)

// SessionBindings 提供会话检索、显式冷打开、关闭与历史分页读取的桌面绑定。
type SessionBindings struct {
	runtime runtimeAccess
}

// AgentSnapshot 是面向桌面前端的单个主/子代理开屏快照，整合静态身份、历史累计与实时运行态。
type AgentSnapshot struct {
	ID                string           `json:"id"`
	SessionID         string           `json:"sessionId"`
	Role              core.AgentRole   `json:"role"`
	Name              string           `json:"name"`
	DefinitionID      string           `json:"definitionId"`
	ParentAgentID     string           `json:"parentAgentId,omitempty"`
	CreatedAt         time.Time        `json:"createdAt"`
	HasHistory        bool             `json:"hasHistory"`
	State             core.AgentState  `json:"state"`
	ActiveRunID       string           `json:"activeRunId,omitempty"`
	RunStartedAt      time.Time        `json:"runStartedAt,omitzero"`
	LastOutcome       core.RunOutcome  `json:"lastOutcome,omitempty"`
	BaseTotal         core.AgentTotals `json:"baseTotal"`
	ActiveRunProgress core.RunStats    `json:"activeRunProgress"`
}

// SessionApprovalState 是面向桌面前端的会话审批状态快照。
type SessionApprovalState struct {
	SessionID     string             `json:"sessionId"`
	GlobalMode    core.ApprovalMode  `json:"globalMode"`
	SessionMode   *core.ApprovalMode `json:"sessionMode,omitempty"`
	EffectiveMode core.ApprovalMode  `json:"effectiveMode"`
}

// OpenedSession 是显式冷开会话后返回给桌面前端的只读值快照。
type OpenedSession struct {
	Session        core.Session         `json:"session"`
	PrimaryAgentID string               `json:"primaryAgentId"`
	Agents         []AgentSnapshot      `json:"agents"`
	PrimaryHistory HistoryPage          `json:"primaryHistory"`
	Approval       SessionApprovalState `json:"approval"`
}

// SearchSessions 跨项目按标题或 ID 分页检索会话。
func (b *SessionBindings) SearchSessions(
	ctx context.Context,
	query string,
	page core.PageRequest,
) (core.SessionList, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.SessionList{}, err
	}
	list, err := app.SearchSessions(ctx, query, page)
	if err != nil {
		return core.SessionList{}, wrapBindingError(err)
	}
	if list.Sessions == nil {
		list.Sessions = []core.Session{}
	}
	return list, nil
}

// OpenSession 显式冷开指定项目下的会话，返回去 reasoning_state 的扁平首屏、成员名册与审批快照。
func (b *SessionBindings) OpenSession(
	ctx context.Context,
	projectID string,
	sessionID string,
) (OpenedSession, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return OpenedSession{}, err
	}
	opened, err := app.OpenSession(ctx, projectID, sessionID)
	if err != nil {
		return OpenedSession{}, wrapBindingError(err)
	}
	return projectOpenedSession(opened), nil
}

// CloseSession 等待指定会话停运、关闭句柄并从项目注册表注销。
func (b *SessionBindings) CloseSession(ctx context.Context, projectID, sessionID string) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.CloseSession(ctx, projectID, sessionID); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// ReadHistoryPage 读取已打开会话指定名册成员的反向历史分页，返回扁平可见条目。
func (b *SessionBindings) ReadHistoryPage(
	ctx context.Context,
	projectID string,
	sessionID string,
	agentID string,
	before *int64,
	limit int,
) (HistoryPage, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return HistoryPage{}, err
	}
	page, err := app.ReadHistoryPage(ctx, projectID, sessionID, agentID, before, limit)
	if err != nil {
		return HistoryPage{}, wrapBindingError(err)
	}
	return projectHistoryPage(page), nil
}

func projectOpenedSession(opened sdk.OpenedSession) OpenedSession {
	activeByID := make(map[string]*sdk.ActiveRun, len(opened.Runtime.Subagents))
	for i := range opened.Runtime.Subagents {
		active := &opened.Runtime.Subagents[i]
		activeByID[active.AgentID] = active
	}

	agents := make([]AgentSnapshot, 0, 1+len(opened.Subagents))
	agents = append(agents, projectAgentSnapshot(opened.Session.ID, opened.Primary, opened.Runtime.Primary))
	for _, sub := range opened.Subagents {
		agents = append(agents, projectAgentSnapshot(opened.Session.ID, sub, activeByID[sub.ID]))
	}

	var sessionMode *core.ApprovalMode
	if opened.Approval.SessionMode != nil {
		sessionMode = new(*opened.Approval.SessionMode)
	}
	return OpenedSession{
		Session:        opened.Session,
		PrimaryAgentID: opened.Primary.ID,
		Agents:         agents,
		PrimaryHistory: projectHistoryPage(opened.History),
		Approval: SessionApprovalState{
			SessionID:     opened.Session.ID,
			GlobalMode:    opened.Approval.GlobalMode,
			SessionMode:   sessionMode,
			EffectiveMode: opened.Approval.EffectiveMode,
		},
	}
}

func projectAgentSnapshot(
	sessionID string,
	summary sdk.AgentSummary,
	active *sdk.ActiveRun,
) AgentSnapshot {
	snap := AgentSnapshot{
		ID:            summary.ID,
		SessionID:     sessionID,
		Role:          summary.Header.Role,
		Name:          summary.Header.Name,
		DefinitionID:  summary.Header.DefinitionID,
		ParentAgentID: summary.Header.ParentAgentID,
		CreatedAt:     summary.Header.At,
		HasHistory:    summary.HasHistory,
		State:         core.AgentIdle,
		LastOutcome:   summary.LastOutcome,
		BaseTotal:     summary.Totals,
	}
	if active != nil {
		snap.State = cmp.Or(active.State, core.AgentIdle)
		snap.ActiveRunID = active.RunID
		snap.RunStartedAt = active.StartedAt
		snap.ActiveRunProgress = active.Stats
	}
	return snap
}
