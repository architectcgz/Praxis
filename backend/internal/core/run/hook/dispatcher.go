package hook

import (
	"context"
	"errors"
	"log/slog"
	"slices"
)

const (
	pointBeforeUserInput     = "BeforeUserInput"
	pointAfterUserInput      = "AfterUserInput"
	pointBeforeRun           = "BeforeRun"
	pointAfterRun            = "AfterRun"
	pointBeforeModelRequest  = "BeforeModelRequest"
	pointAfterModelRequest   = "AfterModelRequest"
	pointBeforeToolExecution = "BeforeToolExecution"
	pointAfterToolExecution  = "AfterToolExecution"
	pointBeforeCompression   = "BeforeCompression"
	pointAfterCompression    = "AfterCompression"
)

// RunHooks 按切入点分组注册用户输入、Run 与模型请求相关的强类型扩展钩子。
type RunHooks struct {
	BeforeUserInput    []BeforeUserInputHook
	AfterUserInput     []AfterUserInputHook
	BeforeRun          []BeforeRunHook
	AfterRun           []AfterRunHook
	BeforeModelRequest []BeforeModelRequestHook
	AfterModelRequest  []AfterModelRequestHook
}

// RunDispatcher 在装配期冻结用户输入、Run 与模型请求 3 组切入点的注册顺序，构造后内部切片不可变且支持无锁并发分发。
// RunDispatcher == nil 时跳过处理器调用（Before* 仍遵循 ctx 取消优先，After* 直接返回）。
type RunDispatcher struct {
	beforeUserInput    []BeforeUserInputHook
	afterUserInput     []AfterUserInputHook
	beforeRun          []BeforeRunHook
	afterRun           []AfterRunHook
	beforeModelRequest []BeforeModelRequestHook
	afterModelRequest  []AfterModelRequestHook
}

// NewRunDispatcher 冻结用户输入、Run 与模型请求扩展处理器注册顺序。
func NewRunDispatcher(hooks RunHooks) *RunDispatcher {
	return &RunDispatcher{
		beforeUserInput:    slices.Clone(hooks.BeforeUserInput),
		afterUserInput:     slices.Clone(hooks.AfterUserInput),
		beforeRun:          slices.Clone(hooks.BeforeRun),
		afterRun:           slices.Clone(hooks.AfterRun),
		beforeModelRequest: slices.Clone(hooks.BeforeModelRequest),
		afterModelRequest:  slices.Clone(hooks.AfterModelRequest),
	}
}

// BeforeUserInput 按注册顺序检查原文，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *RunDispatcher) BeforeUserInput(ctx context.Context, input UserInput) error {
	if d == nil {
		return ctx.Err()
	}
	return runBefore(ctx, pointBeforeUserInput, d.beforeUserInput, func(h BeforeUserInputHook) error {
		return h.BeforeUserInput(ctx, input)
	})
}

// AfterUserInput 观察失败仅记诊断日志，不影响已提交消息，也不阻断后续观察者。
func (d *RunDispatcher) AfterUserInput(ctx context.Context, input UserInput) {
	if d == nil {
		return
	}
	runAfter(
		pointAfterUserInput,
		d.afterUserInput,
		func(h AfterUserInputHook) error {
			return h.AfterUserInput(ctx, input)
		},
		"sessionId", input.SessionID,
		"agentId", input.AgentID,
		"runId", input.RunID,
	)
}

// BeforeRun 按注册顺序分发 Run 启动前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *RunDispatcher) BeforeRun(ctx context.Context, start RunStart) error {
	if d == nil {
		return ctx.Err()
	}
	return runBefore(ctx, pointBeforeRun, d.beforeRun, func(h BeforeRunHook) error {
		return h.BeforeRun(ctx, start)
	})
}

// AfterRun 按注册顺序执行全部 Run 终态后置观察钩子，失败汇总记诊断日志。
func (d *RunDispatcher) AfterRun(ctx context.Context, result RunResult) {
	if d == nil {
		return
	}
	runAfter(
		pointAfterRun,
		d.afterRun,
		func(h AfterRunHook) error {
			return h.AfterRun(ctx, result)
		},
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
	)
}

// BeforeModelRequest 按注册顺序分发单次模型请求前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *RunDispatcher) BeforeModelRequest(ctx context.Context, call ModelCall) error {
	if d == nil {
		return ctx.Err()
	}
	return runBefore(ctx, pointBeforeModelRequest, d.beforeModelRequest, func(h BeforeModelRequestHook) error {
		return h.BeforeModelRequest(ctx, call)
	})
}

// AfterModelRequest 按注册顺序执行全部单次模型请求后置观察钩子，失败汇总记诊断日志。
func (d *RunDispatcher) AfterModelRequest(ctx context.Context, result ModelCallResult) {
	if d == nil {
		return
	}
	runAfter(
		pointAfterModelRequest,
		d.afterModelRequest,
		func(h AfterModelRequestHook) error {
			return h.AfterModelRequest(ctx, result)
		},
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
		"requestId", result.RequestID,
	)
}

// ToolHooks 按切入点分组注册单个工具执行相关的强类型扩展钩子。
type ToolHooks struct {
	BeforeToolExecution []BeforeToolExecutionHook
	AfterToolExecution  []AfterToolExecutionHook
}

// ToolDispatcher 在装配期冻结单个工具执行前后切入点的注册顺序，构造后内部切片不可变且支持无锁并发分发。
// ToolDispatcher == nil 时跳过处理器调用（Before* 仍遵循 ctx 取消优先，After* 直接返回）。
type ToolDispatcher struct {
	beforeToolExecution []BeforeToolExecutionHook
	afterToolExecution  []AfterToolExecutionHook
}

// NewToolDispatcher 冻结工具执行扩展处理器注册顺序。
func NewToolDispatcher(hooks ToolHooks) *ToolDispatcher {
	return &ToolDispatcher{
		beforeToolExecution: slices.Clone(hooks.BeforeToolExecution),
		afterToolExecution:  slices.Clone(hooks.AfterToolExecution),
	}
}

// BeforeToolExecution 按注册顺序分发单个工具执行前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *ToolDispatcher) BeforeToolExecution(ctx context.Context, call ToolCall) error {
	if d == nil {
		return ctx.Err()
	}
	return runBefore(ctx, pointBeforeToolExecution, d.beforeToolExecution, func(h BeforeToolExecutionHook) error {
		return h.BeforeToolExecution(ctx, call)
	})
}

// AfterToolExecution 按注册顺序执行全部单个工具执行后置观察钩子，失败汇总记诊断日志。
func (d *ToolDispatcher) AfterToolExecution(ctx context.Context, result ToolCallResult) {
	if d == nil {
		return
	}
	runAfter(
		pointAfterToolExecution,
		d.afterToolExecution,
		func(h AfterToolExecutionHook) error {
			return h.AfterToolExecution(ctx, result)
		},
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
		"callId", result.CallID,
		"tool", result.Name,
	)
}

// CompressionHooks 按切入点分组注册上下文压缩相关的强类型扩展钩子。
type CompressionHooks struct {
	BeforeCompression []BeforeCompressionHook
	AfterCompression  []AfterCompressionHook
}

// CompressionDispatcher 在装配期冻结上下文压缩前后切入点的注册顺序，构造后内部切片不可变且支持无锁并发分发。
// CompressionDispatcher == nil 时跳过处理器调用（Before* 仍遵循 ctx 取消优先，After* 直接返回）。
type CompressionDispatcher struct {
	beforeCompression []BeforeCompressionHook
	afterCompression  []AfterCompressionHook
}

// NewCompressionDispatcher 冻结上下文压缩扩展处理器注册顺序。
func NewCompressionDispatcher(hooks CompressionHooks) *CompressionDispatcher {
	return &CompressionDispatcher{
		beforeCompression: slices.Clone(hooks.BeforeCompression),
		afterCompression:  slices.Clone(hooks.AfterCompression),
	}
}

// BeforeCompression 按注册顺序分发上下文压缩前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *CompressionDispatcher) BeforeCompression(ctx context.Context, compression Compression) error {
	if d == nil {
		return ctx.Err()
	}
	return runBefore(ctx, pointBeforeCompression, d.beforeCompression, func(h BeforeCompressionHook) error {
		return h.BeforeCompression(ctx, compression)
	})
}

// AfterCompression 按注册顺序执行全部上下文压缩后置观察钩子，失败汇总记诊断日志。
func (d *CompressionDispatcher) AfterCompression(ctx context.Context, result CompressionResult) {
	if d == nil {
		return
	}
	runAfter(
		pointAfterCompression,
		d.afterCompression,
		func(h AfterCompressionHook) error {
			return h.AfterCompression(ctx, result)
		},
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
	)
}

func runBefore[H any](
	ctx context.Context,
	point string,
	handlers []H,
	call func(H) error,
) error {
	for _, handler := range handlers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := call(handler); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: point, Cause: err}
		}
	}
	return ctx.Err()
}

func runAfter[H any](
	point string,
	handlers []H,
	call func(H) error,
	attrs ...any,
) {
	if len(handlers) == 0 {
		return
	}
	var errs []error
	for _, handler := range handlers {
		if err := call(handler); err != nil {
			errs = append(errs, &Error{Point: point, Cause: err})
		}
	}
	logObserverErrors(point, errs, attrs...)
}

func logObserverErrors(point string, errs []error, attrs ...any) {
	joined := errors.Join(errs...)
	if joined == nil {
		return
	}
	args := make([]any, 0, len(attrs)+4)
	args = append(args, "point", point)
	args = append(args, attrs...)
	args = append(args, "error", joined)
	slog.Warn("after hook observer failed", args...)
}
