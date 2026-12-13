package sdk

import (
	"context"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/core/run"
	"praxis/internal/core/run/approval"
)

type SubmitUserInputRequest struct {
	ProjectID string           `json:"projectId"`
	SessionID string           `json:"sessionId"`
	Prompt    string           `json:"prompt"`
	Model     core.ModelChoice `json:"model"`
}

type SubmitResult struct {
	RunID string `json:"runId"`
}

type CompactSessionRequest struct {
	ProjectID string           `json:"projectId"`
	SessionID string           `json:"sessionId"`
	Model     core.ModelChoice `json:"model"`
	Focus     string           `json:"focus,omitempty"`
}

type CompactResult struct {
	Changed      bool `json:"changed"`
	BeforeTokens int  `json:"beforeTokens"`
	AfterTokens  int  `json:"afterTokens"`
}

type ApprovalDecision struct {
	ProjectID string `json:"projectId"`
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	RunID     string `json:"runId"`
	CallID    string `json:"callId"`
	Approved  bool   `json:"approved"`
}

type ActiveRun struct {
	AgentID   string          `json:"agentId"`
	RunID     string          `json:"runId"`
	StartedAt time.Time       `json:"startedAt,omitzero"`
	State     core.AgentState `json:"state,omitempty"`
	Stats     core.RunStats   `json:"stats"`
}

type RuntimeSnapshot struct {
	Primary   *ActiveRun  `json:"primary,omitempty"`
	Subagents []ActiveRun `json:"subagents"`
}

func runtimeSnapshot(value run.RuntimeSnapshot) RuntimeSnapshot {
	result := RuntimeSnapshot{Subagents: make([]ActiveRun, len(value.Subagents))}
	if value.Primary != nil {
		result.Primary = new(ActiveRun(*value.Primary))
	}
	for i, active := range value.Subagents {
		result.Subagents[i] = ActiveRun(active)
	}
	return result
}

func (a *App) SubmitUserInput(ctx context.Context, req SubmitUserInputRequest) (SubmitResult, error) {
	if err := a.enter(ctx); err != nil {
		return SubmitResult{}, err
	}
	defer a.leave()
	if err := validateSubmission(req); err != nil {
		return SubmitResult{}, err
	}
	s, release, err := a.acquireSession(req.ProjectID, req.SessionID, true)
	if err != nil {
		return SubmitResult{}, err
	}
	defer release()
	result, err := a.rt.Coordinator.StartMainRun(ctx, s, run.StartMainRunRequest{
		Prompt: req.Prompt,
		Model:  req.Model,
	})
	if err != nil {
		return SubmitResult{}, requestError(err)
	}
	return SubmitResult(result), nil
}

func (a *App) CompactSession(ctx context.Context, req CompactSessionRequest) (CompactResult, error) {
	if err := a.enter(ctx); err != nil {
		return CompactResult{}, err
	}
	defer a.leave()
	if err := validateCompaction(req); err != nil {
		return CompactResult{}, err
	}
	s, release, err := a.acquireSession(req.ProjectID, req.SessionID, true)
	if err != nil {
		return CompactResult{}, err
	}
	op, err := a.rt.Coordinator.StartCompaction(ctx, s, run.CompactSessionRequest{
		Model: req.Model,
		Focus: strings.TrimSpace(req.Focus),
	})
	release()
	if err != nil {
		return CompactResult{}, requestError(err)
	}
	result, err := op.Wait(ctx)
	if err != nil {
		return CompactResult{}, requestError(err)
	}
	return CompactResult(result), nil
}

func (a *App) StopRun(ctx context.Context, pid, id, agentID, runID string) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := checkRun(pid, id, agentID, runID); err != nil {
		return err
	}
	return requestError(a.rt.Coordinator.StopRun(ctx, pid, id, agentID, runID))
}

func (a *App) ResolveApproval(ctx context.Context, d ApprovalDecision) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := checkRun(d.ProjectID, d.SessionID, d.AgentID, d.RunID); err != nil {
		return err
	}
	// 调用 ID 由模型提供，不受本地文件名字符集限制。
	if !singleLine(d.CallID) || strings.TrimSpace(d.CallID) == "" {
		return invalid("callId")
	}
	return requestError(a.rt.Coordinator.ResolveApproval(ctx, d.ProjectID, approval.Decision{
		SessionID: d.SessionID,
		AgentID:   d.AgentID,
		RunID:     d.RunID,
		CallID:    d.CallID,
		Approved:  d.Approved,
	}))
}
