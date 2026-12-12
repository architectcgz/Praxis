package core

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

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

// Validate 检查持久化会话元数据的最小完整性，不静默修补输入值。
func (s Session) Validate() error {
	if s.ID == "" || !utf8.ValidString(s.ID) {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "id", ErrParamReason: "invalid"},
			errors.New("session id is required"),
		)
	}
	if s.ProjectID == "" || !utf8.ValidString(s.ProjectID) {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "projectId", ErrParamReason: "invalid"},
			errors.New("session project id is required"),
		)
	}
	if !utf8.ValidString(s.Title) || strings.ContainsAny(s.Title, "\x00\r\n") {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "title", ErrParamReason: "invalid"},
			errors.New("session title must be valid utf-8 without control characters"),
		)
	}
	if !s.State.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "state", ErrParamReason: "invalid"},
			errors.New("session state is invalid"),
		)
	}
	if s.ApprovalMode != nil && !s.ApprovalMode.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "approvalMode", ErrParamReason: "invalid"},
			errors.New("session approval mode is invalid"),
		)
	}
	if s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "timestamps", ErrParamReason: "invalid"},
			errors.New("session timestamps are required"),
		)
	}
	return nil
}
