// Package toolexecution 负责单轮工具批次的 6 步安全门控、只读有界并发/写串行调度与结构化错误回执。
// 本包构造期零全局 Emitter 依赖、无可变请求态，全进程并发安全复用。
package toolexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"praxis/core"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

const (
	defaultMaxReadOnlyConcurrency = 8

	toolNotAvailableMessage = "The requested tool is unavailable in this request. " +
		"Use list_tools to inspect authorized tools and load_tools to load deferred tools for the next request."
	toolRiskDeniedMessage       = "Risk review denied this tool call as dangerous."
	toolApprovalDeniedMessage   = "The user denied this tool call."
	toolGenericDeniedMessage    = "The tool call was denied by the approval policy."
	toolBlockedByHookMessage    = "Tool execution was blocked by a pre-execution hook."
	toolUnexpectedFailMessage   = "The tool execution failed unexpectedly."
	toolInvalidArgumentsMessage = "The tool call arguments are invalid."
	toolOutputSaveFailedMessage = "The tool has already run, but saving its output failed. " +
		"Do not rerun the operation solely to recover its output."
)

// Authorizer 定义主代理高风险工具审批门控的最小接口。
// 主代理注入 *approval.RunGate，子代理传入 nil，使调用方 Loop 无需直接依赖 approval 包。
type Authorizer interface {
	Authorize(ctx context.Context, req approval.Request) (approval.Result, error)
}

// Dependencies 定义工具批执行器构造期注入的只读依赖，构造期零全局 Emitter。
type Dependencies struct {
	Hooks                  *hook.Dispatcher
	Spill                  tools.OutputSpill
	InlineResultBytes      int
	MaxReadOnlyConcurrency int
}

// BatchRequest 描述单轮模型产出的工具调用批次及其运行期只读上下文与预绑定事件出口。
// ResolveTool 由调用方保证非 nil；Authorizer 仅主代理注入；Emit 为可选进度事件投递函数。
type BatchRequest struct {
	SessionID   string
	AgentID     string
	RunID       string
	TurnID      string
	ProjectPath string
	Calls       []provider.ToolCall
	ResolveTool func(name string) tools.Tool
	Authorizer  Authorizer
	Emit        func(core.EventPayload)
}

// CallResult 记录单个工具调用的结构化回执、执行耗时与是否进入真实执行路径。
type CallResult struct {
	CallID   string
	ToolName string
	Result   tools.ToolResult
	Timing   *core.Timing
	Executed bool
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
	hooks                  *hook.Dispatcher
	spill                  tools.OutputSpill
	inlineResultBytes      int
	maxReadOnlyConcurrency int
}

// NewExecutor 构造无可变请求态的跨会话工具批执行器。
func NewExecutor(deps Dependencies) *Executor {
	maxConcurrency := deps.MaxReadOnlyConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = defaultMaxReadOnlyConcurrency
	}
	return &Executor{
		hooks:                  deps.Hooks,
		spill:                  deps.Spill,
		inlineResultBytes:      deps.InlineResultBytes,
		maxReadOnlyConcurrency: maxConcurrency,
	}
}

// ExecuteBatch 按单层循环执行单轮全部工具调用：只读免审批项受限并行，遇到写/需审批/不可用项先等在途并行项收尾再独占串行。
// 工具级可恢复失败（含前置 Hook 拦截）写入对应 CallResult.Result 正常继续；外层取消或存储故障中止后续未启动项并向上返回。
func (e *Executor) ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error) {
	if len(req.Calls) == 0 {
		return BatchResult{}, nil
	}

	results := make([]CallResult, len(req.Calls))
	completed := make([]bool, len(req.Calls))
	parallelErrs := make([]error, len(req.Calls))
	outputDir := e.spill.SessionDir(req.SessionID)
	sem := make(chan struct{}, min(len(req.Calls), e.maxReadOnlyConcurrency))

	var (
		wg             sync.WaitGroup
		hasFatal       atomic.Bool
		pendingStart   int
		reviewUsage    core.UsageTotals
		reviewAttempts int
		fatalErr       error
	)

	waitPending := func(end int) error {
		wg.Wait()
		if pendingStart >= end {
			return nil
		}
		err := pickFatalError(ctx, parallelErrs[pendingStart:end])
		pendingStart = end
		return err
	}

dispatch:
	for idx, call := range req.Calls {
		if err := ctx.Err(); err != nil {
			fatalErr = err
			break
		}
		if hasFatal.Load() {
			break
		}

		tool := req.ResolveTool(call.Name)
		callReq := buildCallRequest(req, outputDir, call, tool)

		if canRunConcurrently(tool) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				fatalErr = ctx.Err()
				break dispatch
			}
			// 信号量与取消或致命早停同时就绪时优先停止派发，不启动后续未开始项。
			if err := ctx.Err(); err != nil {
				<-sem
				fatalErr = err
				break
			}
			if hasFatal.Load() {
				<-sem
				break
			}
			wg.Go(func() {
				defer func() { <-sem }()
				callResult, _, callErr := e.executeCall(ctx, callReq)
				results[idx] = callResult
				completed[idx] = true
				if callErr != nil {
					parallelErrs[idx] = callErr
					hasFatal.Store(true)
				}
			})
			continue
		}

		// 串行屏障：等待当前全部在途并行只读调用自然收尾并收口致命错误。
		if err := waitPending(idx); err != nil {
			fatalErr = err
			break
		}
		if err := ctx.Err(); err != nil {
			fatalErr = err
			break
		}

		callResult, stats, err := e.executeCall(ctx, callReq)
		reviewUsage.AddTotals(stats.usage)
		reviewAttempts += stats.attempts
		results[idx] = callResult
		completed[idx] = true
		pendingStart = idx + 1
		if err != nil {
			fatalErr = err
			break
		}
	}

	if err := waitPending(len(req.Calls)); err != nil {
		fatalErr = err
	}
	if fatalErr != nil {
		fillSkippedResults(ctx, req.Calls, results, completed)
	}

	return BatchResult{
		Results:        results,
		ReviewUsage:    reviewUsage,
		ReviewAttempts: reviewAttempts,
	}, fatalErr
}

// callRequest 描述单个工具调用执行所需的最小只读输入，不含整批调用列表与解析器。
type callRequest struct {
	env        tools.Environment
	turnID     string
	call       provider.ToolCall
	tool       tools.Tool
	authorizer Authorizer
	emit       func(core.EventPayload)
}

type reviewStats struct {
	usage    core.UsageTotals
	attempts int
}

func buildCallRequest(
	req BatchRequest,
	outputDir string,
	call provider.ToolCall,
	tool tools.Tool,
) callRequest {
	return callRequest{
		env: tools.Environment{
			SessionID:       req.SessionID,
			AgentID:         req.AgentID,
			RunID:           req.RunID,
			ProjectPath:     req.ProjectPath,
			OutputDirectory: outputDir,
			CallID:          call.ID,
		},
		turnID:     req.TurnID,
		call:       call,
		tool:       tool,
		authorizer: req.Authorizer,
		emit:       req.Emit,
	}
}

// executeCall 严格按 6 步安全门控执行单个工具调用：
// 1. 授权与加载可见性 -> 2. B5 严格解码与 Prepare -> 3. 主代理审批门控 ->
// 4. BeforeToolExecution 钩子（单工具隔离） -> 5. 执行与 Spill.BoundResult -> 6. AfterToolExecution 钩子。
func (e *Executor) executeCall(
	ctx context.Context,
	req callRequest,
) (CallResult, reviewStats, error) {
	callResult := CallResult{
		CallID:   req.call.ID,
		ToolName: req.call.Name,
	}

	// 第 1 步：授权与加载可见性检查（绝不绕过禁用开关，即便会话处于 bypass 模式）。
	if req.tool == nil {
		callResult.Result = tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolNotAvailable)},
			toolNotAvailableMessage,
		)
		emitToolResult(req.emit, callResult)
		return callResult, reviewStats{}, nil
	}

	// 第 2 步：B5 严格参数 JSON 解码并交由 tool.Prepare 完成路径规范化与参数冻结。
	prepared, prepErr := prepareToolCall(req.env, req.call, req.tool)
	if prepErr != nil {
		if !errors.Is(prepErr, core.ErrInvalidToolCall) {
			logCallWarn(req.env, req.turnID, req.call.Name, "tool preparation returned unclassified error", prepErr)
		}
		callResult.Result = buildPrepareFailureResult(prepErr)
		emitToolResult(req.emit, callResult)
		return callResult, reviewStats{}, nil
	}

	// 第 3 步：审批门控（仅主代理且工具声明需审批；上游装配保证需审批工具必带有效 Authorizer）。
	var stats reviewStats
	if tools.RequiresApproval(req.tool) {
		approved, denialResult, authStats, authErr := authorizeCall(ctx, req, prepared.Input)
		stats = authStats
		if authErr != nil {
			callResult.Result = denialResult
			return callResult, stats, authErr
		}
		if !approved {
			callResult.Result = denialResult
			emitToolResult(req.emit, callResult)
			return callResult, stats, nil
		}
	}

	// 第 4 步：前置扩展钩子（位于审批之后；单工具拦截写入当前回执并记日志，不影响同批其他调用）。
	hookCall := hook.ToolCall{
		SessionID: req.env.SessionID,
		AgentID:   req.env.AgentID,
		RunID:     req.env.RunID,
		TurnID:    req.turnID,
		CallID:    req.call.ID,
		Name:      req.call.Name,
		Input:     string(prepared.Input),
	}
	if hookErr := e.hooks.BeforeToolExecution(ctx, hookCall); hookErr != nil {
		if ctx.Err() != nil && isContextError(hookErr, ctx) {
			callResult.Result = newToolInterruptedResult(
				core.ToolInterruptCanceled,
				"Tool execution was canceled before starting.",
			)
			return callResult, stats, ctx.Err()
		}
		logCallWarn(req.env, req.turnID, req.call.Name, "before tool execution hook blocked tool call", hookErr)
		callResult.Result = tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolExecutionFailed)},
			toolBlockedByHookMessage,
		)
		emitToolResult(req.emit, callResult)
		return callResult, stats, nil
	}

	// 进入真实执行与投递 ToolStarted 之前核对一次取消信号，避免对已取消 Run 产生多余事件与副作用。
	if ctx.Err() != nil {
		callResult.Result = newToolInterruptedResult(
			core.ToolInterruptCanceled,
			"Tool execution was canceled before starting.",
		)
		return callResult, stats, ctx.Err()
	}

	// 第 5、6 步：执行、输出限长转存、推送回执并触发后置观察钩子。
	execResult, err := e.runPreparedCall(ctx, req, prepared, hookCall)
	return execResult, stats, err
}

func authorizeCall(
	ctx context.Context,
	req callRequest,
	frozenInput json.RawMessage,
) (bool, tools.ToolResult, reviewStats, error) {
	authResult, authErr := req.authorizer.Authorize(ctx, approval.Request{
		TurnID:      req.turnID,
		CallID:      req.call.ID,
		ToolName:    req.call.Name,
		FrozenInput: frozenInput,
	})
	stats := reviewStats{
		usage:    authResult.ReviewUsage,
		attempts: authResult.ReviewAttempts,
	}
	if authErr != nil {
		if isStorageError(authErr) {
			return false, newToolInterruptedResult(
				core.ToolInterruptInterrupted,
				"Tool approval failed due to a storage error.",
			), stats, authErr
		}
		if ctx.Err() != nil && isContextError(authErr, ctx) {
			return false, newToolInterruptedResult(
				core.ToolInterruptCanceled,
				"Tool approval was canceled before execution.",
			), stats, ctx.Err()
		}
		return false, newToolInterruptedResult(
			core.ToolInterruptInterrupted,
			"Tool approval failed before execution.",
		), stats, authErr
	}
	if !authResult.Approved {
		return false, buildApprovalDenialResult(authResult.Denial), stats, nil
	}
	return true, tools.ToolResult{}, stats, nil
}

func (e *Executor) runPreparedCall(
	ctx context.Context,
	req callRequest,
	prepared tools.PreparedCall,
	hookCall hook.ToolCall,
) (CallResult, error) {
	span := platform.StartSpan()
	emitPayload(req.emit, core.ToolStarted{
		CallID: req.call.ID,
		Timing: *span.Snapshot(),
	})

	result, execErr := prepared.Execute(ctx)
	timing := span.End()

	result, fatalErr, warnMsg := classifyExecutionResult(ctx, result, execErr)
	if warnMsg != "" {
		logCallWarn(req.env, req.turnID, req.call.Name, warnMsg, execErr)
	}
	hookErr := execErr

	if fatalErr == nil && !isOutputSaveFailure(result) {
		bounded, spillErr := e.spill.BoundResult(req.env.SessionID, result, e.inlineResultBytes)
		if spillErr != nil {
			logCallWarn(req.env, req.turnID, req.call.Name, "tool output spill failed", spillErr)
			sideEffect := result.SideEffect
			result = tools.NewToolFailure(
				core.Failure{Code: string(core.ErrToolOutputSaveFailed)},
				toolOutputSaveFailedMessage,
			)
			result.SideEffect = sideEffect
			hookErr = errors.Join(hookErr, spillErr)
		} else {
			result = bounded
		}
	}

	callResult := CallResult{
		CallID:   req.call.ID,
		ToolName: req.call.Name,
		Result:   result,
		Timing:   timing,
		Executed: true,
	}
	emitToolResult(req.emit, callResult)

	// 仅对实际进入执行路径的调用同步触发后置扩展钩子，错误仅记 praxis.log，不影响已产出结果。
	e.notifyAfterToolExecution(ctx, hookCall, callResult, hookErr)

	return callResult, fatalErr
}

// classifyExecutionResult 纯粹区分系统级致命错误与工具级可恢复失败，并统一归一为受控 ToolResult。
// 第三返回值非空时由调用方记录对应诊断告警，本函数不产生日志副作用。
func classifyExecutionResult(
	ctx context.Context,
	result tools.ToolResult,
	execErr error,
) (tools.ToolResult, error, string) {
	if execErr == nil {
		return result, nil, ""
	}

	sideEffect := result.SideEffect

	if isStorageError(execErr) {
		interrupted := newToolInterruptedResult(
			core.ToolInterruptInterrupted,
			"Tool execution failed due to a storage error.",
		)
		interrupted.SideEffect = sideEffect
		return interrupted, execErr, ""
	}

	if errors.Is(execErr, core.ErrToolOutputSaveFailed) {
		if result.Error == nil || result.Error.Code == "" || result.Text == "" {
			result = tools.NewToolFailure(
				core.Failure{Code: string(core.ErrToolOutputSaveFailed)},
				toolOutputSaveFailedMessage,
			)
			result.SideEffect = sideEffect
		}
		if ctx.Err() != nil {
			return result, ctx.Err(), "tool output save failed"
		}
		return result, nil, "tool output save failed"
	}

	if ctx.Err() != nil && isContextError(execErr, ctx) {
		interrupted := newToolInterruptedResult(
			core.ToolInterruptCanceled,
			"Tool execution was canceled.",
		)
		interrupted.SideEffect = sideEffect
		return interrupted, ctx.Err(), ""
	}

	if result.Error != nil && result.Error.Code != "" && result.Text != "" {
		return result, nil, ""
	}

	if coreErr, ok := errors.AsType[*core.Error](execErr); ok && coreErr != nil && isToolFailureCode(coreErr.Code) {
		failure := coreErr.Failure()
		if coreErr.Code == core.ErrToolInterrupted && !hasStringParam(failure.Params, core.ErrParamReason) {
			failure.Params = map[string]any{core.ErrParamReason: string(core.ToolInterruptInterrupted)}
		}
		normalized := tools.NewToolFailure(failure, toolErrorMessage(coreErr))
		normalized.SideEffect = sideEffect
		return normalized, nil, ""
	}

	if errors.Is(execErr, context.DeadlineExceeded) {
		normalized := tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolTimeout)},
			"The tool execution timed out.",
		)
		normalized.SideEffect = sideEffect
		return normalized, nil, ""
	}

	if errors.Is(execErr, context.Canceled) {
		interrupted := newToolInterruptedResult(
			core.ToolInterruptInterrupted,
			"The tool execution was interrupted.",
		)
		interrupted.SideEffect = sideEffect
		return interrupted, nil, ""
	}

	normalized := tools.NewToolFailure(
		core.Failure{Code: string(core.ErrToolExecutionFailed)},
		toolUnexpectedFailMessage,
	)
	normalized.SideEffect = sideEffect
	return normalized, nil, "tool execution returned unclassified error"
}

func (e *Executor) notifyAfterToolExecution(
	ctx context.Context,
	hookCall hook.ToolCall,
	callResult CallResult,
	hookErr error,
) {
	var errorCode core.ErrorCode
	if callResult.Result.Error != nil {
		errorCode = core.ErrorCode(callResult.Result.Error.Code)
	}
	err := e.hooks.AfterToolExecution(ctx, hook.ToolCallResult{
		ToolCall:  hookCall,
		ErrorCode: errorCode,
		Timing:    *callResult.Timing,
		Err:       hookErr,
	})
	if err != nil {
		slog.Warn(
			"after tool execution hook failed",
			"sessionId", hookCall.SessionID,
			"agentId", hookCall.AgentID,
			"runId", hookCall.RunID,
			"turnId", hookCall.TurnID,
			"callId", hookCall.CallID,
			"tool", hookCall.Name,
			"error", err,
		)
	}
}

func logCallWarn(env tools.Environment, turnID, toolName, msg string, err error) {
	slog.Warn(
		msg,
		"sessionId", env.SessionID,
		"agentId", env.AgentID,
		"runId", env.RunID,
		"turnId", turnID,
		"callId", env.CallID,
		"tool", toolName,
		"error", err,
	)
}

func prepareToolCall(
	env tools.Environment,
	call provider.ToolCall,
	tool tools.Tool,
) (tools.PreparedCall, error) {
	arguments := tool.NewArguments()
	if err := decodeToolArguments(call.Arguments, arguments); err != nil {
		return tools.PreparedCall{}, core.NewError(core.ErrInvalidToolCall, nil, err)
	}
	return tool.Prepare(arguments, env)
}

// decodeToolArguments 在 B5 不可信模型输出边界严格解码单个 JSON 对象，拒绝未知字段与尾随脏字节。
func decodeToolArguments(raw string, target any) error {
	input := strings.TrimSpace(raw)
	if len(input) == 0 || input[0] != '{' {
		return errors.New("tool arguments must be a JSON object")
	}
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("tool arguments must contain a single JSON object")
	}
	return nil
}

func buildPrepareFailureResult(err error) tools.ToolResult {
	coreErr, ok := errors.AsType[*core.Error](err)
	if ok && coreErr != nil && coreErr.Code == core.ErrInvalidToolCall {
		return tools.NewToolFailure(coreErr.Failure(), toolErrorMessage(coreErr))
	}
	return tools.NewToolFailure(
		core.Failure{Code: string(core.ErrInvalidToolCall)},
		toolInvalidArgumentsMessage,
	)
}

func buildApprovalDenialResult(denial *core.Failure) tools.ToolResult {
	if denial == nil || denial.Code == "" {
		return tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolApprovalDenied)},
			toolApprovalDeniedMessage,
		)
	}
	message := toolGenericDeniedMessage
	switch core.ErrorCode(denial.Code) {
	case core.ErrToolRiskDenied:
		message = toolRiskDeniedMessage
	case core.ErrToolApprovalDenied:
		message = toolApprovalDeniedMessage
	}
	return tools.NewToolFailure(*denial, message)
}

func newToolInterruptedResult(reason core.ToolInterruptReason, message string) tools.ToolResult {
	return tools.NewToolFailure(
		core.Failure{
			Code:   string(core.ErrToolInterrupted),
			Params: map[string]any{core.ErrParamReason: string(reason)},
		},
		message,
	)
}

func fillSkippedResults(
	ctx context.Context,
	calls []provider.ToolCall,
	results []CallResult,
	completed []bool,
) {
	reason := core.ToolInterruptInterrupted
	message := "Tool execution was skipped because the batch was interrupted."
	if ctx.Err() != nil {
		reason = core.ToolInterruptCanceled
		message = "Tool execution was skipped because the run was canceled."
	}
	for i, call := range calls {
		if completed[i] {
			continue
		}
		results[i] = CallResult{
			CallID:   call.ID,
			ToolName: call.Name,
			Result:   newToolInterruptedResult(reason, message),
		}
	}
}

// pickFatalError 按调用声明原序归约并发区间的致命错误，避免按协程完成顺序抢码。
// 严格按「存储故障 > 其他致命错误 > 外层取消」选定唯一主错走 %w，其余次错仅以文本留痕，不污染 errors.Is 分支。
func pickFatalError(ctx context.Context, errs []error) error {
	var (
		storageIdx = -1
		otherIdx   = -1
		hasCancel  bool
	)
	for i, err := range errs {
		if err == nil {
			continue
		}
		if isStorageError(err) {
			if storageIdx < 0 {
				storageIdx = i
			}
			continue
		}
		if ctx.Err() != nil && isContextError(err, ctx) {
			hasCancel = true
			continue
		}
		if otherIdx < 0 {
			otherIdx = i
		}
	}

	primaryIdx := storageIdx
	if primaryIdx < 0 {
		primaryIdx = otherIdx
	}
	if primaryIdx < 0 {
		if hasCancel {
			return ctx.Err()
		}
		return nil
	}

	primary := errs[primaryIdx]
	var secondary []string
	cancelNoted := false
	for i, err := range errs {
		if err == nil || i == primaryIdx {
			continue
		}
		if !isStorageError(err) && ctx.Err() != nil && isContextError(err, ctx) {
			if cancelNoted {
				continue
			}
			cancelNoted = true
			secondary = append(secondary, ctx.Err().Error())
			continue
		}
		secondary = append(secondary, err.Error())
	}
	if len(secondary) == 0 {
		return primary
	}
	return fmt.Errorf("%w (additional batch errors: %s)", primary, strings.Join(secondary, "; "))
}

func canRunConcurrently(tool tools.Tool) bool {
	return tool != nil && tools.IsReadOnly(tool) && !tools.RequiresApproval(tool)
}

func isOutputSaveFailure(result tools.ToolResult) bool {
	return result.Error != nil && result.Error.Code == string(core.ErrToolOutputSaveFailed)
}

func emitPayload(emit func(core.EventPayload), payload core.EventPayload) {
	if emit != nil {
		emit(payload)
	}
}

func emitToolResult(emit func(core.EventPayload), callResult CallResult) {
	if emit == nil {
		return
	}
	emit(core.ToolResult{
		CallID: callResult.CallID,
		Name:   callResult.ToolName,
		Text:   callResult.Result.Text,
		Error:  callResult.Result.Error,
		Timing: callResult.Timing,
	})
}

func isStorageError(err error) bool {
	return errors.Is(err, core.ErrExecutionStorageError) || errors.Is(err, core.ErrStorageError)
}

func isContextError(err error, ctx context.Context) bool {
	return errors.Is(err, ctx.Err()) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func isToolFailureCode(code core.ErrorCode) bool {
	switch code {
	case core.ErrInvalidToolCall,
		core.ErrToolNotAvailable,
		core.ErrToolExecutionFailed,
		core.ErrToolTimeout,
		core.ErrToolInterrupted,
		core.ErrToolOutputSaveFailed,
		core.ErrToolRiskDenied,
		core.ErrToolApprovalDenied:
		return true
	default:
		return false
	}
}

func toolErrorMessage(err *core.Error) string {
	if err.Cause != nil {
		return err.Cause.Error()
	}
	return string(err.Code)
}

func hasStringParam(params map[string]any, key string) bool {
	if len(params) == 0 {
		return false
	}
	value, ok := params[key].(string)
	return ok && value != ""
}
