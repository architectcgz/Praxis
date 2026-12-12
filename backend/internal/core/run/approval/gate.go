// Package approval 实现主代理高风险工具调用的分级审批门控与 auto 模式非流式风险审核。
// 本包构造期零全局 Emitter 依赖，仅服务主代理且跨会话并发安全复用。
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

// Dependencies 定义审批门控构造期注入的只读审核策略，构造期零全局 Emitter 依赖。
type Dependencies struct {
	// ReviewPolicy 由装配层从 config.DefaultPolicy().Review 注入。
	ReviewPolicy ReviewPolicy
}

// RunContext 绑定单次主代理 Run 的只读身份、冻结模型配置、会话实时审批模式与业务回调。
type RunContext struct {
	SessionID        string
	AgentID          string
	RunID            string
	ProjectPath      string
	UserInput        string
	Model            core.ModelConfig
	ApprovalMode     func() core.ApprovalMode
	CompleteReview   func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error)
	OnWaitingChanged func(waiting bool)
	Emit             func(turnID string, payload core.EventPayload)
}

// Decision 表示用户针对主代理待决审批单提交的单次人工裁决。
type Decision struct {
	SessionID string
	AgentID   string
	RunID     string
	CallID    string
	Approved  bool
}

// Request 描述需要审批门控裁决的单次工具调用冻结信息。
type Request struct {
	TurnID      string
	CallID      string
	ToolName    string
	FrozenInput json.RawMessage
}

// Outcome 描述单次审批门控的裁决结果以及 auto 模式风险审核累计消耗。
// 无论放行、拒绝还是降级转人工，ReviewUsage 与 ReviewAttempts 均完整回传不漏账。
type Outcome struct {
	Approved       bool
	Denial         *core.Failure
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
	decision  chan bool
}

// Gate 管理全进程跨会话复用的主代理人工审批待决表。
// mu 仅保护 pending 映射的插入、查找与摘除，严禁持锁调用模型、写日志或触发外部回调。
type Gate struct {
	policy ReviewPolicy
	format reviewFormat

	mu      sync.Mutex
	pending map[pendingKey]pendingEntry
}

// NewGate 构造无可变共享配置的跨会话主代理审批门控。
func NewGate(deps Dependencies) *Gate {
	return &Gate{
		policy:  deps.ReviewPolicy,
		format:  newReviewFormat(deps.ReviewPolicy.TargetReasonChars),
		pending: make(map[pendingKey]pendingEntry),
	}
}

// RunGate 绑定单次主代理 Run 的只读上下文并实现工具执行器的审批授权接口。
// 需审批工具由上游串行调度且自身无可变状态，因此无需额外锁。
type RunGate struct {
	gate *Gate
	run  RunContext
}

// ForRun 为单次主代理 Run 绑定只读身份、模型配置与业务回调，返回专属 RunGate。
func (g *Gate) ForRun(run RunContext) *RunGate {
	return &RunGate{
		gate: g,
		run:  run,
	}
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
func (r *RunGate) Authorize(ctx context.Context, req Request) (Outcome, error) {
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	mode := r.run.ApprovalMode()
	if mode == core.ApprovalBypass {
		return Outcome{Approved: true}, nil
	}
	if mode == core.ApprovalAuto {
		return r.authorizeAuto(ctx, req)
	}
	return r.waitForUserApproval(ctx, req, core.ApprovalAsk, nil, Outcome{})
}

func (r *RunGate) authorizeAuto(ctx context.Context, req Request) (Outcome, error) {
	review, err := r.evaluateRisk(ctx, req)
	outcome := Outcome{
		ReviewUsage:    review.usage,
		ReviewAttempts: review.attempts,
	}
	if err != nil {
		return outcome, err
	}
	if !review.assessed {
		return r.waitForUserApproval(ctx, req, core.ApprovalAuto, nil, outcome)
	}

	slog.Info(
		"risk review completed",
		"sessionId", r.run.SessionID,
		"agentId", r.run.AgentID,
		"runId", r.run.RunID,
		"turnId", req.TurnID,
		"callId", req.CallID,
		"tool", req.ToolName,
		"verdict", review.assessment.verdict,
		"attempts", review.attempts,
		"reason", review.assessment.reason,
	)

	switch review.assessment.verdict {
	case core.RiskVerdictSafe:
		outcome.Approved = true
		return outcome, nil
	case core.RiskVerdictDangerous:
		outcome.Denial = &core.Failure{Code: string(core.ErrToolRiskDenied)}
		return outcome, nil
	default:
		return r.waitForUserApproval(ctx, req, core.ApprovalAuto, &review.assessment, outcome)
	}
}

func (r *RunGate) waitForUserApproval(
	ctx context.Context,
	req Request,
	action core.ApprovalMode,
	assessment *riskAssessment,
	outcome Outcome,
) (Outcome, error) {
	if err := ctx.Err(); err != nil {
		return outcome, err
	}

	key := pendingKey{
		runID:  r.run.RunID,
		callID: req.CallID,
	}
	ch := make(chan bool, 1)
	r.gate.registerPending(key, pendingEntry{
		sessionID: r.run.SessionID,
		agentID:   r.run.AgentID,
		decision:  ch,
	})

	r.run.OnWaitingChanged(true)
	defer func() {
		r.gate.removePending(key, ch)
		r.run.Emit(req.TurnID, core.ToolApprovalResolved{
			CallID: req.CallID,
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
	r.run.Emit(req.TurnID, payload)

	select {
	case approved := <-ch:
		// 若裁决到达瞬间外部 Run 已取消，优先响应取消，避免继续推进已中止任务。
		if ctx.Err() != nil {
			return outcome, ctx.Err()
		}
		if !approved {
			outcome.Denial = &core.Failure{Code: string(core.ErrToolApprovalDenied)}
			return outcome, nil
		}
		outcome.Approved = true
		return outcome, nil
	case <-ctx.Done():
		return outcome, ctx.Err()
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
