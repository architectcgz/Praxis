package coordinator

import (
	"context"
	"errors"
	"praxis/internal/engine/approval"
	runmodel "praxis/internal/engine/run"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/errorcode"
	"praxis/internal/identity"
	"praxis/internal/security"
	"time"
)

// SessionView 只包含协调器持有的会话信息与挂起审批。
type SessionView struct {
	Session          sessionmodel.SessionInfo
	PendingApprovals []approval.Approval
}

// loadSession 的调用方必须持有会话锁。
func (s *Coordinator) loadSession(ctx context.Context, id identity.SessionID) (*sessionRuntime, error) {
	s.mu.Lock()
	existing := s.sessions[id]
	closed := s.closed
	closing := existing != nil && existing.closing
	s.mu.Unlock()
	if closed {
		return nil, errCoordinatorClosed
	}
	if closing {
		return nil, errorcode.ErrRequestConflict
	}
	if existing != nil {
		return existing, nil
	}
	info, err := s.sessionRecords.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if info.State != sessionmodel.SessionActive {
		return nil, errorcode.ErrRequestConflict
	}
	project, err := s.projects.Get(ctx, info.ProjectID)
	if err != nil {
		return nil, errorcode.ErrStorage.Wrap(err)
	}
	owner, err := s.sessionLoader.Load(ctx, info)
	if err != nil {
		return nil, err
	}
	owner.SetApprovalMode(info.ApprovalMode)
	runtime := &sessionRuntime{
		sessionID:   id,
		session:     owner,
		projectPath: project.Path,
		subagents:   runmodel.NewSubagents(),
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
		defer cancel()
		_ = owner.Close(closeCtx)
		return nil, errCoordinatorClosed
	}
	s.sessions[id] = runtime
	s.mu.Unlock()
	return runtime, nil
}

func (s *Coordinator) SelectSession(ctx context.Context, id identity.SessionID) (SessionView, error) {
	if err := s.enter(); err != nil {
		return SessionView{}, err
	}
	defer s.running.Done()
	unlock, err := s.lockSession(ctx, id)
	if err != nil {
		return SessionView{}, err
	}
	defer unlock()
	_, err = s.loadSession(ctx, id)
	if err != nil {
		return SessionView{}, err
	}
	info, err := s.sessionRecords.Get(ctx, id)
	if err != nil {
		return SessionView{}, err
	}
	pendingApprovals, err := s.approvals.ListSessionApprovals(ctx, id)
	if err != nil {
		return SessionView{}, err
	}
	return SessionView{
		Session:          info,
		PendingApprovals: pendingApprovals,
	}, nil
}

func (s *Coordinator) releaseSession(ctx context.Context, id identity.SessionID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	runtime := s.sessions[id]
	s.mu.Unlock()
	if runtime == nil {
		return nil
	}
	err := runtime.session.Close(ctx)
	if ctx.Err() == nil {
		s.mu.Lock()
		delete(s.sessions, id)
		s.mu.Unlock()
	}
	return errors.Join(err, ctx.Err())
}

// CloseSession 禁止新的输入，取消所属执行，并在完成信号后释放会话。
func (s *Coordinator) CloseSession(ctx context.Context, id identity.SessionID) error {
	if err := s.enter(); err != nil {
		return err
	}
	defer s.running.Done()
	ctx, cancel := context.WithTimeout(ctx, s.shutdownTimeout)
	defer cancel()
	unlock, err := s.lockSession(ctx, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	runtime := s.sessions[id]
	var active *activeRun
	if runtime != nil {
		runtime.closing = true
		active = runtime.active
	}
	s.mu.Unlock()
	unlock()
	if runtime != nil {
		runtime.subagents.CancelAll(context.Canceled)
	}
	if active != nil {
		active.cancel(context.Canceled)
		select {
		case <-active.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if runtime != nil {
		if err := runtime.subagents.Wait(ctx); err != nil {
			return err
		}
	}
	unlock, err = s.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return s.releaseSession(ctx, id)
}

// SetApprovalMode 在持久化成功后更新会话内存中的审批覆盖，不改变应用配置。
func (s *Coordinator) SetApprovalMode(ctx context.Context, id identity.SessionID, mode *security.ApprovalMode) (sessionmodel.SessionInfo, error) {
	if err := s.enter(); err != nil {
		return sessionmodel.SessionInfo{}, err
	}
	defer s.running.Done()
	unlock, err := s.lockSession(ctx, id)
	if err != nil {
		return sessionmodel.SessionInfo{}, err
	}
	defer unlock()
	s.mu.Lock()
	runtime := s.sessions[id]
	closing := runtime != nil && runtime.closing
	s.mu.Unlock()
	if runtime == nil {
		return sessionmodel.SessionInfo{}, errorcode.ErrNotFound
	}
	if closing {
		return sessionmodel.SessionInfo{}, errorcode.ErrRequestConflict
	}
	info, err := s.sessionRecords.SetApprovalMode(ctx, id, mode, time.Now().UTC())
	if err != nil {
		return sessionmodel.SessionInfo{}, err
	}
	runtime.session.SetApprovalMode(info.ApprovalMode)
	return info, nil
}

func (s *Coordinator) AgentHistory(ctx context.Context, id identity.SessionID, agentID identity.AgentID, before *int64, limit int) (sessionmodel.HistoryPage, error) {
	if err := s.enter(); err != nil {
		return sessionmodel.HistoryPage{}, err
	}
	defer s.running.Done()
	s.mu.Lock()
	runtime := s.sessions[id]
	closing := runtime != nil && runtime.closing
	s.mu.Unlock()
	if runtime == nil {
		return sessionmodel.HistoryPage{}, errorcode.ErrNotFound
	}
	if closing {
		return sessionmodel.HistoryPage{}, errorcode.ErrRequestConflict
	}
	return runtime.session.AgentPage(ctx, agentID, before, limit)
}
