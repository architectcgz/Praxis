package run

import (
	"context"
	"time"

	"praxis/core"
	"praxis/internal/core/run/approval"
)

type ActiveRun struct {
	AgentID   string
	RunID     string
	StartedAt time.Time
	State     core.AgentState
	Stats     core.RunStats
}

type RuntimeSnapshot struct {
	Primary   *ActiveRun
	Subagents []ActiveRun
}

func (c *Coordinator) ActiveSnapshot(projectID, sessionID string) RuntimeSnapshot {
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil || slot.projectID != projectID || slot.kind != slotRun {
		c.mu.Unlock()
		return RuntimeSnapshot{}
	}
	r := slot.run
	c.mu.Unlock()
	if r == nil {
		return RuntimeSnapshot{Primary: &ActiveRun{AgentID: slot.agentID, RunID: slot.runID}}
	}
	return RuntimeSnapshot{Primary: new(r.snapshot()), Subagents: r.children.snapshots()}
}

func (c *Coordinator) ResolveApproval(ctx context.Context, projectID string, decision approval.Decision) error {
	c.mu.Lock()
	slot := c.slots[decision.SessionID]
	valid := slot != nil && slot.kind == slotRun && slot.projectID == projectID &&
		slot.run != nil && !slot.stopping &&
		slot.agentID == decision.AgentID && slot.runID == decision.RunID
	c.mu.Unlock()
	if !valid {
		return core.NewError(core.ErrNotFound, map[string]any{core.ErrParamResource: "approval"}, nil)
	}
	return c.deps.ApprovalGate.Resolve(ctx, decision)
}

// StopRun 精确绑定原任务。锁外仅调用已经捕获的取消函数，不再按会话重新查找。
func (c *Coordinator) StopRun(ctx context.Context, projectID, sessionID, agentID, runID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil || slot.projectID != projectID || slot.kind != slotRun {
		c.mu.Unlock()
		return core.NewError(core.ErrNotFound, map[string]any{core.ErrParamResource: "agent"}, nil)
	}
	if slot.agentID == agentID && slot.runID == runID {
		slot.stopping = true
		c.mu.Unlock()
		slot.cancel(errMainUserStopped)
		return nil
	}
	r := slot.run
	c.mu.Unlock()
	if r == nil {
		return core.NewError(core.ErrConflict, nil, nil)
	}
	return r.children.stop(agentID, runID, errSubagentUserStopped)
}

// StopSession 只在会话关门并排空短操作后调用。输入检查未返回时只登记停止，不打断检查。
func (c *Coordinator) StopSession(ctx context.Context, projectID, sessionID string) error {
	c.mu.Lock()
	slot := c.slots[sessionID]
	if slot == nil || slot.projectID != projectID {
		c.mu.Unlock()
		return nil
	}
	slot.stopping = true
	cancel := slot.kind == slotCompaction || slot.committing
	c.mu.Unlock()
	if cancel {
		slot.cancel(errExecutionCancelled)
	}
	return slot.wait(ctx)
}

func (s *mainSlot) wait(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown 先封闭准入并对所有主槽发出取消，再共享调用方的退出预算等待结算。
func (c *Coordinator) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	slots := make([]*mainSlot, 0, len(c.slots))
	for _, slot := range c.slots {
		slot.stopping = true
		slots = append(slots, slot)
	}
	c.mu.Unlock()
	for _, slot := range slots {
		slot.cancel(errExecutionCancelled)
	}
	for _, slot := range slots {
		if err := slot.wait(ctx); err != nil {
			return err
		}
	}
	return nil
}
