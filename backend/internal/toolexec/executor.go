// Package toolexec 实现两阶段工具准备、审批门控、只读有界并发与写操作串行屏障的批执行管道。
package toolexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	maxReadOnlyConcurrency = 8

	toolStepStarted   = "started"
	toolStepCompleted = "completed"
	toolStepFailed    = "failed"
	toolStepDenied    = "denied"
)

// ToolCall 描述模型单轮产出的单个待执行工具调用请求。
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// Authorizer 抽象工具执行器消费的最小审批门控接口（交互式 *approval.RunGate 或非交互式 ScheduleAuthorizer）。
type Authorizer interface {
	Authorize(ctx context.Context, req approval.Request) (approval.Result, error)
}

// BatchRequest 描述单轮工具调用批次及其冻结只读运行环境。
type BatchRequest struct {
	Env        toolcore.Environment
	RunID      string
	Speaker    string
	Turn       int
	Calls      []ToolCall
	Tools      *toolcore.ToolSet
	Authorizer Authorizer
	OnEvent    func(core.StreamEvent)
}

// CallResult 保存单个工具调用的结构化执行回执、耗时、溢盘路径与审批追踪结果。
type CallResult struct {
	CallID         string
	ToolName       string
	Text           string
	OK             bool
	ErrText        string
	DurationMS     int64
	SpilledPath    string
	Data           any
	ApprovalResult *approval.Result
}

// BatchResult 按请求原序返回整批工具调用回执，并汇总自动风险审核的 Token 与请求统计。
type BatchResult struct {
	Results        []CallResult
	ReviewUsage    core.Usage
	ReviewAttempts int
}

// Executor 编排工具两阶段校验、审批门控、只读并发/写串行调度与大输出溢盘，无可变状态、并发安全复用。
type Executor struct {
	spill *toolcore.OutputSpill
}

// NewExecutor 构造工具批执行器。
func NewExecutor(spill *toolcore.OutputSpill) *Executor {
	return &Executor{
		spill: spill,
	}
}

// ExecuteBatch 按确定性顺序归还整批工具结果：
// 1. 未知工具立即返回失败回执；
// 2. 只读免审批工具在并发上限 8 内并行执行；
// 3. 写入或需审批工具触发串行屏障，等待在途只读任务完成后顺序审批并执行；
// 4. 工具级可恢复失败与审批拒绝/超时写入 CallResult 继续对话，仅外层取消或审批链路异常中止剩余派发。
func (e *Executor) ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error) {
	if len(req.Calls) == 0 {
		return BatchResult{}, nil
	}

	results := make([]CallResult, len(req.Calls))
	runner := batchRunner{
		executor:   e,
		env:        req.Env,
		runID:      req.RunID,
		speaker:    req.Speaker,
		turn:       req.Turn,
		authorizer: req.Authorizer,
		onEvent:    req.OnEvent,
	}
	if runner.env.Spill == nil {
		runner.env.Spill = e.spill
	}

	sem := make(chan struct{}, min(len(req.Calls), maxReadOnlyConcurrency))
	var (
		wg             sync.WaitGroup
		dispatched     int
		reviewUsage    core.Usage
		reviewAttempts int
		abortErr       error
	)

dispatch:
	for idx, call := range req.Calls {
		if err := ctx.Err(); err != nil {
			abortErr = err
			break
		}

		tool, ok := req.Tools.Lookup(call.Name)
		if !ok {
			results[idx] = runner.unknownToolResult(call)
			dispatched = idx + 1
			continue
		}

		if toolcore.IsReadOnly(tool) && !toolcore.RequiresApproval(tool) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				abortErr = ctx.Err()
				break dispatch
			}
			if err := ctx.Err(); err != nil {
				<-sem
				abortErr = err
				break
			}
			dispatched = idx + 1
			wg.Go(func() {
				defer func() { <-sem }()
				res, _, _ := runner.executeOne(ctx, tool, call)
				results[idx] = res
			})
			continue
		}

		// 写操作或需审批调用必须等待所有在途并发只读调用收尾，保证副作用时序与审批交互清晰。
		wg.Wait()
		if err := ctx.Err(); err != nil {
			abortErr = err
			break
		}

		dispatched = idx + 1
		res, stats, err := runner.executeOne(ctx, tool, call)
		reviewUsage = reviewUsage.Add(stats.usage)
		reviewAttempts += stats.attempts
		results[idx] = res
		if err != nil {
			abortErr = err
			break
		}
	}

	wg.Wait()
	if abortErr == nil {
		abortErr = ctx.Err()
	}
	if dispatched < len(req.Calls) {
		fillSkippedResults(ctx, abortErr, req.Calls[dispatched:], results[dispatched:])
	}

	return BatchResult{
		Results:        results,
		ReviewUsage:    reviewUsage,
		ReviewAttempts: reviewAttempts,
	}, abortErr
}

type batchRunner struct {
	executor   *Executor
	env        toolcore.Environment
	runID      string
	speaker    string
	turn       int
	authorizer Authorizer
	onEvent    func(core.StreamEvent)
}

type reviewStats struct {
	usage    core.Usage
	attempts int
}

func (r *batchRunner) unknownToolResult(call ToolCall) CallResult {
	res := CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
		OK:       false,
		ErrText:  fmt.Sprintf("unknown tool %q", call.Name),
		Text:     fmt.Sprintf("Tool %q is not available for this agent.", call.Name),
	}
	r.emitToolState(call.ID, call.Name, toolStepFailed, false)
	return res
}

func (r *batchRunner) executeOne(
	ctx context.Context,
	tool toolcore.Tool,
	call ToolCall,
) (CallResult, reviewStats, error) {
	// 第 1 阶段：在不可信模型边界解码 JSON 对象参数并交由工具 Prepare 冻结安全边界。
	args := tool.NewArguments()
	if err := toolcore.DecodeArguments(call.Arguments, args); err != nil {
		res := r.prepareFailure(call, err)
		return res, reviewStats{}, nil
	}
	prepared, err := tool.Prepare(ctx, r.env, args)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return interruptedResult(call, "Tool preparation was canceled."), reviewStats{}, err
		}
		res := r.prepareFailure(call, err)
		return res, reviewStats{}, nil
	}

	// 第 2 阶段：高风险或需审批工具执行前通过审批门控。
	var (
		stats    reviewStats
		authCopy *approval.Result
	)
	if toolcore.RequiresApproval(tool) {
		blocked, authRes, authErr := r.authorize(ctx, call, prepared)
		stats = reviewStats{
			usage:    authRes.ReviewUsage,
			attempts: authRes.ReviewAttempts,
		}
		copied := authRes
		authCopy = &copied
		if authErr != nil {
			blocked.ApprovalResult = authCopy
			return blocked, stats, authErr
		}
		if blocked.CallID != "" {
			blocked.ApprovalResult = authCopy
			r.emitToolState(call.ID, call.Name, toolStepDenied, false)
			return blocked, stats, nil
		}
	}

	// 第 3 阶段：执行已冻结闭包并应用 50KiB/10MiB 输出溢盘保护。
	r.emitToolState(call.ID, call.Name, toolStepStarted, false)
	span := platform.StartSpan()
	rawRes, execErr := prepared.Execute(ctx)
	timings := span.End()

	spill := r.spillStore()
	if spill != nil {
		bounded, spillErr := spill.BoundResult(r.env.RoomID, rawRes)
		if spillErr != nil {
			slog.Warn(
				"spill oversized tool output failed",
				"roomId", r.env.RoomID,
				"callId", call.ID,
				"tool", call.Name,
				"error", spillErr,
			)
		} else {
			rawRes = bounded
		}
	}

	if execErr != nil {
		if ctx.Err() != nil && errors.Is(execErr, ctx.Err()) {
			res := interruptedResult(call, "Tool execution was canceled.")
			res.DurationMS = timings.TotalMS
			res.SpilledPath = rawRes.SpilledPath
			res.ApprovalResult = authCopy
			return res, stats, nil
		}
		slog.Warn(
			"tool execution failed",
			"roomId", r.env.RoomID,
			"agentId", r.env.AgentID,
			"callId", call.ID,
			"tool", call.Name,
			"kind", core.ErrorKindOf(execErr),
		)
		res := CallResult{
			CallID:         call.ID,
			ToolName:       call.Name,
			Text:           formatExecutionError(rawRes.Text, execErr),
			OK:             false,
			ErrText:        execErr.Error(),
			DurationMS:     timings.TotalMS,
			SpilledPath:    rawRes.SpilledPath,
			Data:           rawRes.Data,
			ApprovalResult: authCopy,
		}
		r.emitToolState(call.ID, call.Name, toolStepFailed, false)
		return res, stats, nil
	}

	res := CallResult{
		CallID:         call.ID,
		ToolName:       call.Name,
		Text:           rawRes.Text,
		OK:             true,
		DurationMS:     timings.TotalMS,
		SpilledPath:    rawRes.SpilledPath,
		Data:           rawRes.Data,
		ApprovalResult: authCopy,
	}
	r.emitToolState(call.ID, call.Name, toolStepCompleted, true)
	return res, stats, nil
}

func (r *batchRunner) prepareFailure(call ToolCall, err error) CallResult {
	res := CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
		OK:       false,
		ErrText:  err.Error(),
		Text:     fmt.Sprintf("Invalid tool call arguments: %s", err.Error()),
	}
	r.emitToolState(call.ID, call.Name, toolStepFailed, false)
	return res
}

func (r *batchRunner) authorize(
	ctx context.Context,
	call ToolCall,
	prepared toolcore.PreparedCall,
) (CallResult, approval.Result, error) {
	if r.authorizer == nil {
		denied := approval.Result{
			Outcome: approval.OutcomeDenied,
			Reason:  "no approval gate configured",
		}
		return CallResult{
			CallID:   call.ID,
			ToolName: call.Name,
			OK:       false,
			ErrText:  denied.Reason,
			Text:     "Tool execution denied: no approval policy is configured.",
		}, denied, nil
	}

	authRes, err := r.authorizer.Authorize(ctx, approval.Request{
		RoomID:     r.env.RoomID,
		RunID:      r.runID,
		AgentID:    r.env.AgentID,
		Speaker:    r.speaker,
		Turn:       r.turn,
		CallID:     call.ID,
		ToolName:   call.Name,
		Summary:    prepared.Summary,
		RawPreview: prepared.RawPreview,
		RawArgs:    call.Arguments,
	})
	if err != nil {
		msg := "Tool approval was interrupted before execution."
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			msg = "Tool approval was canceled before execution."
		}
		return interruptedResult(call, msg), authRes, err
	}
	if authRes.Outcome.Allowed() {
		return CallResult{}, authRes, nil
	}

	reason := strings.TrimSpace(authRes.Reason)
	if reason == "" {
		reason = string(authRes.Outcome)
	}
	var text string
	switch authRes.Outcome {
	case approval.OutcomeTimedOut:
		text = "Tool execution denied: approval timed out."
	case approval.OutcomeRiskDenied:
		text = fmt.Sprintf("Risk review denied this tool call: %s", reason)
	default:
		text = fmt.Sprintf("Tool call denied: %s", reason)
	}
	return CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
		OK:       false,
		ErrText:  reason,
		Text:     text,
	}, authRes, nil
}

func (r *batchRunner) spillStore() *toolcore.OutputSpill {
	if r.executor != nil && r.executor.spill != nil {
		return r.executor.spill
	}
	return r.env.Spill
}

func (r *batchRunner) emitToolState(callID, toolName, step string, ok bool) {
	if r.onEvent == nil {
		return
	}
	r.onEvent(core.StreamEvent{
		Kind:     core.EventToolState,
		RoomID:   r.env.RoomID,
		RunID:    r.runID,
		AgentID:  r.env.AgentID,
		Speaker:  r.speaker,
		Turn:     r.turn,
		CallID:   callID,
		ToolName: toolName,
		ToolStep: step,
		ToolOK:   ok,
		At:       time.Now().UTC(),
	})
}

func interruptedResult(call ToolCall, message string) CallResult {
	return CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
		OK:       false,
		ErrText:  message,
		Text:     message,
	}
}

func fillSkippedResults(
	ctx context.Context,
	abortErr error,
	calls []ToolCall,
	dst []CallResult,
) {
	msg := "Tool execution was skipped because the batch was interrupted."
	if ctx.Err() != nil && errors.Is(abortErr, ctx.Err()) {
		msg = "Tool execution was skipped because the run was canceled."
	}
	for i, call := range calls {
		dst[i] = interruptedResult(call, msg)
	}
}

func formatExecutionError(partial string, err error) string {
	trimmed := strings.TrimSpace(partial)
	if trimmed == "" {
		return fmt.Sprintf("Tool execution failed: %s", err.Error())
	}
	return fmt.Sprintf("%s\n\n[error: %s]", trimmed, err.Error())
}
