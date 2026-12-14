package hook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"praxis/core"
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

// Dispatcher 在装配期冻结 5 组扩展切入点的注册顺序，构造后内部切片不可变且支持无锁并发分发。
// Dispatcher == nil 时跳过处理器调用（Before* 仍遵循 ctx 取消优先，After* 直接返回）；回调在业务锁外同步执行，注册处理器须支持多会话并发调用。
type Dispatcher struct {
	beforeUserInput     []BeforeUserInputHook
	afterUserInput      []AfterUserInputHook
	beforeRun           []BeforeRunHook
	afterRun            []AfterRunHook
	beforeModelRequest  []BeforeModelRequestHook
	afterModelRequest   []AfterModelRequestHook
	beforeToolExecution []BeforeToolExecutionHook
	afterToolExecution  []AfterToolExecutionHook
	beforeCompression   []BeforeCompressionHook
	afterCompression    []AfterCompressionHook
}

// NewDispatcher 校验并冻结扩展处理器注册顺序；每个注册项必须非 nil 且至少实现 1 个业务切入点接口。
func NewDispatcher(hooks ...any) (*Dispatcher, error) {
	dispatcher := &Dispatcher{}
	for _, candidate := range hooks {
		if isNilHook(candidate) {
			return nil, invalidHookRegistrationError(errors.New("hook registration is nil"))
		}

		matched := false
		if handler, ok := candidate.(BeforeUserInputHook); ok {
			dispatcher.beforeUserInput = append(dispatcher.beforeUserInput, handler)
			matched = true
		}
		if handler, ok := candidate.(AfterUserInputHook); ok {
			dispatcher.afterUserInput = append(dispatcher.afterUserInput, handler)
			matched = true
		}
		if handler, ok := candidate.(BeforeRunHook); ok {
			dispatcher.beforeRun = append(dispatcher.beforeRun, handler)
			matched = true
		}
		if handler, ok := candidate.(AfterRunHook); ok {
			dispatcher.afterRun = append(dispatcher.afterRun, handler)
			matched = true
		}
		if handler, ok := candidate.(BeforeModelRequestHook); ok {
			dispatcher.beforeModelRequest = append(dispatcher.beforeModelRequest, handler)
			matched = true
		}
		if handler, ok := candidate.(AfterModelRequestHook); ok {
			dispatcher.afterModelRequest = append(dispatcher.afterModelRequest, handler)
			matched = true
		}
		if handler, ok := candidate.(BeforeToolExecutionHook); ok {
			dispatcher.beforeToolExecution = append(dispatcher.beforeToolExecution, handler)
			matched = true
		}
		if handler, ok := candidate.(AfterToolExecutionHook); ok {
			dispatcher.afterToolExecution = append(dispatcher.afterToolExecution, handler)
			matched = true
		}
		if handler, ok := candidate.(BeforeCompressionHook); ok {
			dispatcher.beforeCompression = append(dispatcher.beforeCompression, handler)
			matched = true
		}
		if handler, ok := candidate.(AfterCompressionHook); ok {
			dispatcher.afterCompression = append(dispatcher.afterCompression, handler)
			matched = true
		}
		if !matched {
			return nil, invalidHookRegistrationError(fmt.Errorf("unsupported hook registration %T", candidate))
		}
	}
	return dispatcher, nil
}

func invalidHookRegistrationError(cause error) *core.Error {
	return core.NewError(
		core.ErrInvalidValue,
		map[string]any{
			core.ErrParamField:  "hooks",
			core.ErrParamReason: "invalid",
		},
		cause,
	)
}

// BeforeUserInput 按注册顺序检查原文，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeUserInput(ctx context.Context, input UserInput) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeUserInput {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeUserInput(ctx, input); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: pointBeforeUserInput, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterUserInput 观察失败仅记诊断日志，不影响已提交消息，也不阻断后续观察者。
func (d *Dispatcher) AfterUserInput(ctx context.Context, input UserInput) {
	if d == nil || len(d.afterUserInput) == 0 {
		return
	}
	var errs []error
	for _, handler := range d.afterUserInput {
		if err := handler.AfterUserInput(ctx, input); err != nil {
			errs = append(errs, &Error{Point: pointAfterUserInput, Cause: err})
		}
	}
	logObserverErrors(
		pointAfterUserInput,
		errs,
		"sessionId", input.SessionID,
		"agentId", input.AgentID,
		"runId", input.RunID,
	)
}

// BeforeRun 按注册顺序分发 Run 启动前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeRun(ctx context.Context, start RunStart) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeRun {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeRun(ctx, start); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: pointBeforeRun, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterRun 按注册顺序执行全部 Run 终态后置观察钩子，失败汇总记诊断日志。
func (d *Dispatcher) AfterRun(ctx context.Context, result RunResult) {
	if d == nil || len(d.afterRun) == 0 {
		return
	}
	var errs []error
	for _, handler := range d.afterRun {
		if err := handler.AfterRun(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterRun, Cause: err})
		}
	}
	logObserverErrors(
		pointAfterRun,
		errs,
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
	)
}

// BeforeModelRequest 按注册顺序分发单次模型请求前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeModelRequest(ctx context.Context, call ModelCall) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeModelRequest {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeModelRequest(ctx, call); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: pointBeforeModelRequest, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterModelRequest 按注册顺序执行全部单次模型请求后置观察钩子，失败汇总记诊断日志。
func (d *Dispatcher) AfterModelRequest(ctx context.Context, result ModelCallResult) {
	if d == nil || len(d.afterModelRequest) == 0 {
		return
	}
	var errs []error
	for _, handler := range d.afterModelRequest {
		if err := handler.AfterModelRequest(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterModelRequest, Cause: err})
		}
	}
	logObserverErrors(
		pointAfterModelRequest,
		errs,
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
		"requestId", result.RequestID,
	)
}

// BeforeToolExecution 按注册顺序分发单个工具执行前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeToolExecution(ctx context.Context, call ToolCall) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeToolExecution {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeToolExecution(ctx, call); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: pointBeforeToolExecution, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterToolExecution 按注册顺序执行全部单个工具执行后置观察钩子，失败汇总记诊断日志。
func (d *Dispatcher) AfterToolExecution(ctx context.Context, result ToolCallResult) {
	if d == nil || len(d.afterToolExecution) == 0 {
		return
	}
	var errs []error
	for _, handler := range d.afterToolExecution {
		if err := handler.AfterToolExecution(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterToolExecution, Cause: err})
		}
	}
	logObserverErrors(
		pointAfterToolExecution,
		errs,
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
		"callId", result.CallID,
		"tool", result.Name,
	)
}

// BeforeCompression 按注册顺序分发上下文压缩前置拦截钩子，外层取消或超时优先返回，否则遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeCompression(ctx context.Context, compression Compression) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeCompression {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeCompression(ctx, compression); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &Error{Point: pointBeforeCompression, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterCompression 按注册顺序执行全部上下文压缩后置观察钩子，失败汇总记诊断日志。
func (d *Dispatcher) AfterCompression(ctx context.Context, result CompressionResult) {
	if d == nil || len(d.afterCompression) == 0 {
		return
	}
	var errs []error
	for _, handler := range d.afterCompression {
		if err := handler.AfterCompression(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterCompression, Cause: err})
		}
	}
	logObserverErrors(
		pointAfterCompression,
		errs,
		"sessionId", result.SessionID,
		"agentId", result.AgentID,
		"runId", result.RunID,
	)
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

func isNilHook(candidate any) bool {
	if candidate == nil {
		return true
	}
	value := reflect.ValueOf(candidate)
	switch value.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		return value.IsNil()
	default:
		return false
	}
}
