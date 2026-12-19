// Package approval 实现主代理高风险工具调用的分级审批门控与 auto 模式非流式风险审核。
// 审批门控仅服务主代理，跨会话共享待决表，事件回调按次绑定。
package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"praxis/core"
	"praxis/internal/modelcall"
	"praxis/internal/provider"
)

const approvalResource = "approval"

// RunContext 绑定单次主代理 Run 的冻结模型配置、会话实时审批模式、事件回调与业务回调。
type RunContext struct {
	WorkDir          string
	UserInput        string
	Model            core.ModelConfig
	ApprovalMode     func() core.ApprovalMode
	Emit             func(core.Event)
	CompleteReview   func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error)
	OnWaitingChanged func(waiting bool)
}

// PendingInfo 描述当前挂起等待人工裁决的主代理审批单只读摘要。
type PendingInfo struct {
	SessionID string
	AgentID   string
	RunID     string
	CallID    string
	ToolName  string
}

// Decision 表示用户针对主代理待决审批单提交的单次人工裁决。
type Decision struct {
	SessionID string
	AgentID   string
	RunID     string
	CallID    string
	Approved  bool
}

// Request 中的来源同时用于登记待决项和投递审批事件，确保裁决与工具调用归属一致。
type Request struct {
	Source      core.EventSource
	CallID      string
	ToolName    string
	FrozenInput json.RawMessage
}

// Outcome 表示单次审批门控的互斥裁决结果；零值不等于放行，避免漏赋值误放行。
type Outcome string

const (
	OutcomeApproved       Outcome = "approved"
	OutcomeRiskDenied     Outcome = "risk_denied"
	OutcomeApprovalDenied Outcome = "approval_denied"
)

// Result 描述单次审批门控的裁决结果以及 auto 模式风险审核累计消耗。
// 无论放行、拒绝还是降级转人工，ReviewUsage 与 ReviewAttempts 均完整回传不漏账。
type Result struct {
	Outcome        Outcome
	ReviewUsage    core.UsageTotals
	ReviewAttempts int
}

type pendingKey struct {
	runID  string
	callID string
}

type pendingEntry struct {
	sessionID string
	agentID   string
	toolName  string
	decision  chan bool
}

// Gate 管理全进程跨会话复用的主代理人工审批待决表。
// mu 仅保护 pending 映射的插入、查找与摘除，严禁持锁调用模型、写日志或触发外部回调。
type Gate struct {
	format reviewFormat

	mu      sync.Mutex
	pending map[pendingKey]pendingEntry
}

// NewGate 构造无可变共享配置的跨会话主代理审批门控。
func NewGate() *Gate {
	return &Gate{
		format:  newReviewFormat(),
		pending: make(map[pendingKey]pendingEntry),
	}
}

// RunGate 绑定单次主代理 Run 的只读上下文并实现工具执行器的审批授权接口。
// 需审批工具由上游串行调度且自身无可变状态，因此无需额外锁。
type RunGate struct {
	gate *Gate
	run  RunContext
}

// ForRun 为单次主代理 Run 绑定模型配置与业务回调，返回专属 RunGate。
func (g *Gate) ForRun(run RunContext) *RunGate {
	return &RunGate{
		gate: g,
		run:  run,
	}
}

// PendingForRun 查找指定主任务当前挂起的待审批项并返回只读副本。
// 需审批工具串行执行，同一主 Run 至多存在 1 条挂起项。
func (g *Gate) PendingForRun(sessionID, agentID, runID string) (PendingInfo, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, entry := range g.pending {
		if key.runID == runID && entry.sessionID == sessionID && entry.agentID == agentID {
			return PendingInfo{
				SessionID: entry.sessionID,
				AgentID:   entry.agentID,
				RunID:     key.runID,
				CallID:    key.callID,
				ToolName:  entry.toolName,
			}, true
		}
	}
	return PendingInfo{}, false
}

// Resolve 处理前端提交的主代理单次人工审批裁决。
// 同一 (RunID, CallID) 至多裁决一次并核对 SessionID/AgentID 归属；不存在、归属不匹配、已裁决或已取消时返回 generic.not_found。
func (g *Gate) Resolve(ctx context.Context, decision Decision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := pendingKey{
		runID:  decision.RunID,
		callID: decision.CallID,
	}

	g.mu.Lock()
	entry, ok := g.pending[key]
	if !ok || entry.sessionID != decision.SessionID || entry.agentID != decision.AgentID {
		g.mu.Unlock()
		return core.NewError(
			core.ErrNotFound,
			map[string]any{core.ErrParamResource: approvalResource},
			fmt.Errorf(
				"pending approval for session %q agent %q run %q call %q not found",
				decision.SessionID,
				decision.AgentID,
				decision.RunID,
				decision.CallID,
			),
		)
	}
	delete(g.pending, key)
	entry.decision <- decision.Approved
	close(entry.decision)
	g.mu.Unlock()
	return nil
}

// Authorize 按当前会话实时生效的 ApprovalMode 执行 bypass / ask / auto 审批裁决。
func (r *RunGate) Authorize(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	mode := r.run.ApprovalMode()
	if mode == core.ApprovalBypass {
		return Result{Outcome: OutcomeApproved}, nil
	}
	if mode == core.ApprovalAuto {
		return r.authorizeAuto(ctx, req)
	}
	return r.waitForUserApproval(ctx, req, core.ApprovalAsk, nil, Result{})
}

func (r *RunGate) authorizeAuto(ctx context.Context, req Request) (Result, error) {
	review, err := r.evaluateRisk(ctx, req)
	result := Result{
		ReviewUsage:    review.usage,
		ReviewAttempts: review.attempts,
	}
	if err != nil {
		return result, err
	}
	if !review.assessed {
		return r.waitForUserApproval(ctx, req, core.ApprovalAuto, nil, result)
	}

	slog.Info(
		"risk review completed",
		"sessionId", req.Source.SessionID,
		"agentId", req.Source.AgentID,
		"runId", req.Source.RunID,
		"turnId", req.Source.TurnID,
		"callId", req.CallID,
		"tool", req.ToolName,
		"verdict", review.assessment.verdict,
		"attempts", review.attempts,
		"reason", review.assessment.reason,
	)

	switch review.assessment.verdict {
	case core.RiskVerdictSafe:
		result.Outcome = OutcomeApproved
		return result, nil
	case core.RiskVerdictDangerous:
		result.Outcome = OutcomeRiskDenied
		return result, nil
	default:
		return r.waitForUserApproval(ctx, req, core.ApprovalAuto, &review.assessment, result)
	}
}

func (r *RunGate) waitForUserApproval(
	ctx context.Context,
	req Request,
	action core.ApprovalMode,
	assessment *riskAssessment,
	result Result,
) (Result, error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}

	key := pendingKey{
		runID:  req.Source.RunID,
		callID: req.CallID,
	}
	ch := make(chan bool, 1)
	r.gate.registerPending(key, pendingEntry{
		sessionID: req.Source.SessionID,
		agentID:   req.Source.AgentID,
		toolName:  req.ToolName,
		decision:  ch,
	})

	r.run.OnWaitingChanged(true)
	defer func() {
		r.gate.removePending(key, ch)
		r.run.Emit(core.Event{
			Source:  req.Source,
			Payload: core.ToolApprovalResolved{CallID: req.CallID},
		})
		r.run.OnWaitingChanged(false)
	}()

	payload := core.ToolApprovalRequired{
		CallID: req.CallID,
		Name:   req.ToolName,
		Input:  string(req.FrozenInput),
		Action: action,
	}
	if assessment != nil {
		payload.RiskVerdict = assessment.verdict
		payload.AIRiskReason = assessment.reason
	}
	r.run.Emit(core.Event{Source: req.Source, Payload: payload})

	select {
	case approved := <-ch:
		// 若裁决到达瞬间外部 Run 已取消，优先响应取消，避免继续推进已中止任务。
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if !approved {
			result.Outcome = OutcomeApprovalDenied
			return result, nil
		}
		result.Outcome = OutcomeApproved
		return result, nil
	case <-ctx.Done():
		return result, ctx.Err()
	}
}

func (g *Gate) registerPending(key pendingKey, entry pendingEntry) {
	g.mu.Lock()
	g.pending[key] = entry
	g.mu.Unlock()
}

func (g *Gate) removePending(key pendingKey, ch chan bool) {
	g.mu.Lock()
	if entry, ok := g.pending[key]; ok && entry.decision == ch {
		delete(g.pending, key)
		close(ch)
	}
	g.mu.Unlock()
}
