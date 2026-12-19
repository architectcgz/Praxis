package run

import (
	"context"

	"praxis/core"
	"praxis/internal/core/run/approval"
)

// SessionStatus 描述单会话在运行期调度器中的三态占用情况，与持久化归档状态正交。
type SessionStatus string

const (
	SessionIdle       SessionStatus = "idle"
	SessionRunning    SessionStatus = "running"
	SessionCompacting SessionStatus = "compacting"
)

// SessionStatus 按 sessionID 返回当前会话在调度器主槽中的运行状态。
func (c *Coordinator) SessionStatus(sessionID string) SessionStatus {
	c.mu.Lock()
	slot := c.slots[sessionID]
	var kind slotKind
	if slot != nil {
		kind = slot.kind
	}
	c.mu.Unlock()

	switch kind {
	case slotRun:
		return SessionRunning
	case slotCompaction:
		return SessionCompacting
	default:
		return SessionIdle
	}
}

// PendingApproval 按 sessionID 查询当前活跃主任务挂起的人工审批摘要。
func (c *Coordinator) PendingApproval(sessionID string) (approval.PendingInfo, bool) {
	c.mu.Lock()
	slot := c.slots[sessionID]
	var agentID, runID string
	valid := slot != nil && slot.kind == slotRun && slot.run != nil && slot.stopCause == nil
	if valid {
		agentID = slot.agentID
		runID = slot.runID
	}
	c.mu.Unlock()
	if !valid {
		return approval.PendingInfo{}, false
	}
	return c.deps.ApprovalGate.PendingForRun(sessionID, agentID, runID)
}

func (c *Coordinator) ResolveApproval(ctx context.Context, decision approval.Decision) error {
	c.mu.Lock()
	slot := c.slots[decision.SessionID]
	valid := slot != nil && slot.kind == slotRun &&
		slot.run != nil && slot.stopCause == nil &&
		slot.agentID == decision.AgentID && slot.runID == decision.RunID
	c.mu.Unlock()
	if !valid {
		return core.NewError(core.ErrNotFound, map[string]any{core.ErrParamResource: "approval"}, nil)
	}
	return c.deps.ApprovalGate.Resolve(ctx, decision)
}

// StopActive 按 sessionID 取消当前活跃主任务或主动压缩，不阻塞等待结算，返回是否命中活跃主槽。
func (c *Coordinator) StopActive(sessionID string) bool {
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil {
		c.mu.Unlock()
		return false
	}
	cause := errExecutionCancelled
	if slot.kind == slotRun {
		cause = errMainUserStopped
	}
	if slot.stopCause == nil {
		slot.stopCause = cause
	} else {
		cause = slot.stopCause
	}
	c.mu.Unlock()
	slot.cancel(cause)
	return true
}

// StopRun 精确绑定原任务。锁外仅调用已经捕获的取消函数，不再按会话重新查找。
func (c *Coordinator) StopRun(ctx context.Context, sessionID, agentID, runID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil || slot.kind != slotRun {
		c.mu.Unlock()
		return core.NewError(core.ErrNotFound, map[string]any{core.ErrParamResource: "agent"}, nil)
	}
	if slot.agentID == agentID && slot.runID == runID {
		cause := errMainUserStopped
		if slot.stopCause == nil {
			slot.stopCause = cause
		} else {
			cause = slot.stopCause
		}
		c.mu.Unlock()
		slot.cancel(cause)
		return nil
	}
	r := slot.run
	c.mu.Unlock()
	if r == nil {
		return core.NewError(core.ErrNotFound, map[string]any{core.ErrParamResource: "agent"}, nil)
	}
	return r.children.stop(agentID, runID, errSubagentUserStopped)
}

// StopSession 只在会话关门并排空短操作后调用；此时若主槽仍存在，均已完成提交，可直接取消并等待释放。
func (c *Coordinator) StopSession(ctx context.Context, sessionID string) error {
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil {
		c.mu.Unlock()
		return nil
	}
	cause := errExecutionCancelled
	if slot.stopCause == nil {
		slot.stopCause = cause
	} else {
		cause = slot.stopCause
	}
	c.mu.Unlock()
	slot.cancel(cause)
	return slot.wait(ctx)
}

func (s *mainSlot) wait(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown 先封闭准入并对所有主槽发出取消，再共享调用方的退出预算等待结算。
func (c *Coordinator) Shutdown(ctx context.Context) error {
	type cancelTarget struct {
		slot  *mainSlot
		cause error
	}
	c.mu.Lock()
	c.closed = true
	targets := make([]cancelTarget, 0, len(c.slots))
	for _, slot := range c.slots {
		if slot.stopCause == nil {
			slot.stopCause = errExecutionCancelled
		}
		targets = append(targets, cancelTarget{
			slot:  slot,
			cause: slot.stopCause,
		})
	}
	c.mu.Unlock()
	for _, target := range targets {
		target.slot.cancel(target.cause)
	}
	for _, target := range targets {
		if err := target.slot.wait(ctx); err != nil {
			return err
		}
	}
	return nil
}
