// Package toolexecution 负责单轮工具批次的 6 步安全门控、只读有界并发/写串行调度与结构化错误回执。
// 执行器跨会话共享，事件来源由每批请求独立提供。
package toolexecution

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"

	"praxis/core"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

const (
	toolRiskDeniedMessage     = "Risk review denied this tool call as dangerous."
	toolApprovalDeniedMessage = "The user denied this tool call."
	toolBlockedByHookMessage  = "Tool execution was blocked by a pre-execution hook."
)

// Authorizer 定义主代理高风险工具审批门控的最小接口。
// 主代理注入 *approval.RunGate，子代理传入 nil，使调用方 Loop 无需直接依赖 approval 包。
type Authorizer interface {
	Authorize(ctx context.Context, req approval.Request) (approval.Result, error)
}

// Dependencies 定义工具批执行器构造期注入的只读依赖。
// MaxReadOnlyConcurrency 须由调用方按策略提供正数。
type Dependencies struct {
	Emitter                func(core.Event)
	Hooks                  *hook.Dispatcher
	Spill                  tools.OutputSpill
	InlineResultBytes      int
	MaxReadOnlyConcurrency int
}

// BatchRequest 描述单轮模型产出的工具调用批次及其运行期只读上下文。
// Calls 非空且 ResolveTool 非 nil 由调用方保证；Authorizer 仅主代理注入。
type BatchRequest struct {
	Source      core.EventSource
	ProjectPath string
	Calls       []provider.ToolCall
	ResolveTool func(name string) (tools.Tool, *tools.CallError)
	Authorizer  Authorizer
}

// CallResult 记录单个工具调用的结构化回执与执行耗时。
type CallResult struct {
	CallID   string
	ToolName string
	Result   tools.ToolResult
	Timing   *core.Timing
}

// BatchResult 按 req.Calls 原序归还整组工具回执，并汇总 auto 模式风险审核累计消耗。
type BatchResult struct {
	Results        []CallResult
	ReviewUsage    core.UsageTotals
	ReviewAttempts int
}

// Executor 编排单轮工具批次的 6 步安全门控、只读并发/写串行调度与超长输出转存。
// 构造完成后内部状态完全只读，零锁且支持全进程并发安全复用。
type Executor struct {
	emitter                func(core.Event)
	hooks                  *hook.Dispatcher
	spill                  tools.OutputSpill
	inlineResultBytes      int
	maxReadOnlyConcurrency int
}

// NewExecutor 构造无可变请求态的跨会话工具批执行器。
// MaxReadOnlyConcurrency 须由调用方按运行策略保证为正数，内部直接信任使用。
func NewExecutor(deps Dependencies) *Executor {
	return &Executor{
		emitter:                deps.Emitter,
		hooks:                  deps.Hooks,
		spill:                  deps.Spill,
		inlineResultBytes:      deps.InlineResultBytes,
		maxReadOnlyConcurrency: deps.MaxReadOnlyConcurrency,
	}
}

// ExecuteBatch 对不可用项立即返回回执，只读免审批项有界并行，写入或需审批项等待在途调用结束后串行执行。
// 工具级可恢复失败（含审批拒绝与前置 Hook 拦截）写入对应 CallResult.Result 正常继续；仅审批异常或外层取消中止后续派发并向上返回。
func (e *Executor) ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error) {
	results := make([]CallResult, len(req.Calls))
	batch := toolBatch{
		executor:    e,
		source:      req.Source,
		projectPath: req.ProjectPath,
		outputDir:   e.spill.SessionDir(req.Source.SessionID),
		authorizer:  req.Authorizer,
	}
	sem := make(chan struct{}, min(len(req.Calls), e.maxReadOnlyConcurrency))

	var (
		wg             sync.WaitGroup
		dispatched     int
		reviewUsage    core.UsageTotals
		reviewAttempts int
		abortErr       error
	)

dispatch:
	for idx, call := range req.Calls {
		if err := ctx.Err(); err != nil {
			abortErr = err
			break
		}

		// 第 1 步：不可用项不执行工具，无需等待在途调用，回执按原索引保序。
		tool, resolveErr := req.ResolveTool(call.Name)
		if resolveErr != nil {
			results[idx] = batch.callErrorResult(call, resolveErr)
			dispatched = idx + 1
			continue
		}

		if tools.IsReadOnly(tool) && !tools.RequiresApproval(tool) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				abortErr = ctx.Err()
				break dispatch
			}
			// 信号量与取消同时就绪时优先停止派发，不启动后续未开始项。
			if err := ctx.Err(); err != nil {
				<-sem
				abortErr = err
				break
			}
			dispatched = idx + 1
			wg.Go(func() {
				// 释放并发名额。
				defer func() { <-sem }()
				callResult, _, _ := batch.executeCall(ctx, tool, call)
				results[idx] = callResult
			})
			continue
		}

		// 串行屏障：等待当前全部在途并行只读调用自然收尾。
		wg.Wait()
		if err := ctx.Err(); err != nil {
			abortErr = err
			break
		}

		dispatched = idx + 1
		callResult, stats, err := batch.executeCall(ctx, tool, call)
		reviewUsage.AddTotals(stats.usage)
		reviewAttempts += stats.attempts
		results[idx] = callResult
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

// toolBatch 持有单轮工具批次共享的只读执行上下文，不含整批调用列表、解析器与可变调度状态。
type toolBatch struct {
	executor    *Executor
	source      core.EventSource
	projectPath string
	outputDir   string
	authorizer  Authorizer
}

type reviewStats struct {
	usage    core.UsageTotals
	attempts int
}

func (b *toolBatch) callErrorResult(call provider.ToolCall, callErr *tools.CallError) CallResult {
	result := CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
		Result:   callErr.Result(),
	}
	b.emitToolResult(result)
	return result
}

// executeCall 只接收已通过本轮授权与加载检查的工具。
func (b *toolBatch) executeCall(
	ctx context.Context,
	tool tools.Tool,
	call provider.ToolCall,
) (CallResult, reviewStats, error) {
	callResult := CallResult{
		CallID:   call.ID,
		ToolName: call.Name,
	}

	// 第 2 步：B5 严格参数 JSON 解码并交由 tool.Prepare 完成路径规范化与参数冻结。
	prepared, prepErr := b.prepareToolCall(tool, call)
	if prepErr != nil {
		return b.callErrorResult(call, prepErr), reviewStats{}, nil
	}

	// 第 3 步：审批门控（仅主代理且工具声明需审批；上游装配保证需审批工具必带有效 Authorizer）。
	var stats reviewStats
	if tools.RequiresApproval(tool) {
		blockedResult, authStats, authErr := b.authorizeCall(ctx, call, prepared.Input)
		stats = authStats
		if authErr != nil {
			callResult.Result = *blockedResult
			return callResult, stats, authErr
		}
		if blockedResult != nil {
			callResult.Result = *blockedResult
			b.emitToolResult(callResult)
			return callResult, stats, nil
		}
	}

	// 第 4 步：前置扩展钩子（位于审批之后；单工具拦截写入当前回执并记日志，不影响同批其他调用）。
	hookCall := hook.ToolCall{
		SessionID: b.source.SessionID,
		AgentID:   b.source.AgentID,
		RunID:     b.source.RunID,
		TurnID:    b.source.TurnID,
		CallID:    call.ID,
		Name:      call.Name,
		Input:     string(prepared.Input),
	}
	if hookErr := b.executor.hooks.BeforeToolExecution(ctx, hookCall); hookErr != nil {
		// 遵守 hook 取消契约：外层任务 Context 已取消时优先按取消中止，不依赖处理器是否 %w 包装 ctxErr。
		if ctxErr := ctx.Err(); ctxErr != nil {
			callResult.Result = tools.NewToolInterrupted(
				core.ToolInterruptCanceled,
				"Tool execution was canceled before starting.",
				ctxErr,
			)
			return callResult, stats, ctxErr
		}
		b.logWarn("before tool execution hook blocked tool call", call.ID, call.Name, slog.Any("error", hookErr))
		callResult.Result = tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolExecutionFailed)},
			toolBlockedByHookMessage,
		)
		b.emitToolResult(callResult)
		return callResult, stats, nil
	}

	// 进入真实执行与投递 ToolStarted 之前核对一次取消信号，避免对已取消 Run 产生多余事件与副作用。
	if ctxErr := ctx.Err(); ctxErr != nil {
		callResult.Result = tools.NewToolInterrupted(
			core.ToolInterruptCanceled,
			"Tool execution was canceled before starting.",
			ctxErr,
		)
		return callResult, stats, ctxErr
	}

	// 第 5、6 步：执行、输出限长转存、推送回执并触发后置观察钩子。
	return b.runPreparedCall(ctx, prepared, hookCall), stats, nil
}

// prepareToolCall 在 B5 不可信模型输出边界严格解码单个 JSON 对象（拒绝未知字段与尾随脏字节），
// 再交由 tool.Prepare 完成路径规范化与参数冻结。
func (b *toolBatch) prepareToolCall(tool tools.Tool, call provider.ToolCall) (tools.PreparedCall, *tools.CallError) {
	input := strings.TrimSpace(call.Arguments)
	if len(input) == 0 || input[0] != '{' {
		return tools.PreparedCall{}, &tools.CallError{
			Failure: core.Failure{Code: string(core.ErrInvalidToolCall)},
			Message: "Tool arguments must be a JSON object.",
		}
	}
	arguments := tool.NewArguments()
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(arguments); err != nil {
		return tools.PreparedCall{}, &tools.CallError{
			Failure: core.Failure{Code: string(core.ErrInvalidToolCall)},
			Message: "Tool arguments do not match the expected JSON schema.",
			Cause:   err,
		}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return tools.PreparedCall{}, &tools.CallError{
			Failure: core.Failure{Code: string(core.ErrInvalidToolCall)},
			Message: "Tool arguments must contain a single JSON object.",
			Cause:   err,
		}
	}
	return tool.Prepare(arguments, tools.Environment{
		SessionID:       b.source.SessionID,
		AgentID:         b.source.AgentID,
		RunID:           b.source.RunID,
		ProjectPath:     b.projectPath,
		OutputDirectory: b.outputDir,
		CallID:          call.ID,
	})
}

func (b *toolBatch) authorizeCall(
	ctx context.Context,
	call provider.ToolCall,
	frozenInput json.RawMessage,
) (*tools.ToolResult, reviewStats, error) {
	authResult, authErr := b.authorizer.Authorize(ctx, approval.Request{
		Source:      b.source,
		CallID:      call.ID,
		ToolName:    call.Name,
		FrozenInput: frozenInput,
	})
	stats := reviewStats{
		usage:    authResult.ReviewUsage,
		attempts: authResult.ReviewAttempts,
	}
	if authErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(authErr, ctxErr) {
			result := tools.NewToolInterrupted(
				core.ToolInterruptCanceled,
				"Tool approval was canceled before execution.",
				authErr,
			)
			return &result, stats, authErr
		}
		result := tools.NewToolInterrupted(
			core.ToolInterruptInterrupted,
			"Tool approval failed before execution.",
			authErr,
		)
		return &result, stats, authErr
	}
	switch authResult.Outcome {
	case approval.OutcomeApproved:
		return nil, stats, nil
	case approval.OutcomeRiskDenied:
		result := tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolRiskDenied)},
			toolRiskDeniedMessage,
		)
		return &result, stats, nil
	default:
		result := tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolApprovalDenied)},
			toolApprovalDeniedMessage,
		)
		return &result, stats, nil
	}
}

func (b *toolBatch) runPreparedCall(
	ctx context.Context,
	prepared tools.PreparedCall,
	hookCall hook.ToolCall,
) CallResult {
	span := platform.StartSpan()
	b.executor.emitter(core.Event{
		Source:  b.source,
		Payload: core.ToolStarted{CallID: hookCall.CallID, Timing: *span.Snapshot()},
	})

	result := prepared.Execute(ctx)
	timing := span.End()

	result = b.executor.spill.BoundResult(b.source.SessionID, result, b.executor.inlineResultBytes)
	var errorCode core.ErrorCode
	if result.Error != nil {
		errorCode = core.ErrorCode(result.Error.Code)
	}
	// 仅记录工具定位与安全错误分类，绝不把可能含模型输入或外部 stderr 的原始 Cause 写入日志。
	if result.Cause != nil && (ctx.Err() == nil || !errors.Is(result.Cause, ctx.Err())) {
		b.logWarn("tool call failed", hookCall.CallID, hookCall.Name, slog.String("code", string(errorCode)))
	}

	callResult := CallResult{
		CallID:   hookCall.CallID,
		ToolName: hookCall.Name,
		Result:   result,
		Timing:   timing,
	}
	b.emitToolResult(callResult)

	// 仅对实际进入执行路径的调用同步触发后置扩展钩子，错误仅记 praxis.log，不影响已产出结果。
	if err := b.executor.hooks.AfterToolExecution(ctx, hook.ToolCallResult{
		ToolCall:  hookCall,
		ErrorCode: errorCode,
		Timing:    *callResult.Timing,
		Err:       result.Cause,
	}); err != nil {
		b.logWarn("after tool execution hook failed", hookCall.CallID, hookCall.Name, slog.Any("error", err))
	}

	return callResult
}

func (b *toolBatch) emitToolResult(callResult CallResult) {
	b.executor.emitter(core.Event{
		Source: b.source,
		Payload: core.ToolResult{
			CallID: callResult.CallID,
			Name:   callResult.ToolName,
			Text:   callResult.Result.Text,
			Error:  callResult.Result.Error,
			Timing: callResult.Timing,
		},
	})
}

func (b *toolBatch) logWarn(msg, callID, toolName string, detail slog.Attr) {
	slog.Warn(
		msg,
		slog.String("sessionId", b.source.SessionID),
		slog.String("agentId", b.source.AgentID),
		slog.String("runId", b.source.RunID),
		slog.String("turnId", b.source.TurnID),
		slog.String("callId", callID),
		slog.String("tool", toolName),
		detail,
	)
}

func fillSkippedResults(
	ctx context.Context,
	abortErr error,
	calls []provider.ToolCall,
	results []CallResult,
) {
	reason := core.ToolInterruptInterrupted
	message := "Tool execution was skipped because the batch was interrupted."
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(abortErr, ctxErr) {
		reason = core.ToolInterruptCanceled
		message = "Tool execution was skipped because the run was canceled."
	}
	for i, call := range calls {
		results[i] = CallResult{
			CallID:   call.ID,
			ToolName: call.Name,
			Result:   tools.NewToolInterrupted(reason, message, nil),
		}
	}
}
