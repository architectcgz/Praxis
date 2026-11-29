package session

import (
	"context"
	"fmt"
	"praxis/internal/entry"
	"praxis/internal/identity"
	"praxis/internal/security"
	"sync"
	"sync/atomic"
)

// HistoryStore 保存和读取 Agent 的完整 History，不解释 Entry 的业务语义。
type HistoryStore interface {
	CreateSubagent(context.Context, identity.AgentID) error
	RemoveSubagent(context.Context, identity.AgentID) error
	Append(context.Context, identity.AgentID, *entry.Entry) error
	CommitTerminal(context.Context, identity.AgentID, *entry.Entry) error
	ReadBackward(context.Context, identity.AgentID, *int64, int) (HistoryPage, error)
	Close(context.Context) error
}

// Session 的审批覆盖原子发布；agentsMu 只保护成员表，各 Agent 的上下文由所属执行串行访问。
type Session struct {
	approvalOverride atomic.Pointer[security.ApprovalMode]
	agentsMu         sync.RWMutex
	data             *Data
	log              HistoryStore
}

func New(data *Data, log HistoryStore) *Session {
	return &Session{
		data: data,
		log:  log,
	}
}

func (s *Session) SetApprovalMode(override *security.ApprovalMode) {
	if override == nil {
		s.approvalOverride.Store(nil)
		return
	}
	s.approvalOverride.Store(new(*override))
}

func (s *Session) ApprovalMode(global security.ApprovalMode) security.ApprovalMode {
	return security.EffectiveApprovalMode(global, s.approvalOverride.Load())
}

func (s *Session) ApprovalOverride() *security.ApprovalMode {
	return s.approvalOverride.Load()
}

// AgentContext 返回指定 Agent 最近摘要及之后的活跃历史窗口只读切片，供所属串行执行筛选使用。
func (s *Session) AgentContext(agentID identity.AgentID) ([]*entry.Entry, error) {
	agentCtx := s.agentContext(agentID)
	if agentCtx == nil {
		return nil, fmt.Errorf("agent %s is not part of session", agentID)
	}
	return agentCtx.Entries, nil
}

func (s *Session) agentContext(agentID identity.AgentID) *AgentContext {
	s.agentsMu.RLock()
	agentCtx := s.data.AgentContexts[agentID]
	s.agentsMu.RUnlock()
	return agentCtx
}

func (s *Session) Close(ctx context.Context) error {
	return s.log.Close(ctx)
}
