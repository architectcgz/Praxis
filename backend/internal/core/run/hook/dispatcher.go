package hook

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
// Dispatcher == nil 时所有分发方法均为空操作；回调在业务锁外同步执行，注册处理器须支持多会话并发调用。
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
			return nil, errors.New("hook registration is nil")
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
			return nil, fmt.Errorf("unsupported hook registration %T", candidate)
		}
	}
	return dispatcher, nil
}

// BeforeUserInput 按注册顺序检查原文，取消后不再进入下一个处理器。
func (d *Dispatcher) BeforeUserInput(ctx context.Context, input UserInput) error {
	if d == nil {
		return ctx.Err()
	}
	for _, handler := range d.beforeUserInput {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := handler.BeforeUserInput(ctx, input); err != nil {
			return &Error{Point: pointBeforeUserInput, Cause: err}
		}
	}
	return ctx.Err()
}

// AfterUserInput 观察失败不影响已提交消息，也不能阻断后续观察者。
func (d *Dispatcher) AfterUserInput(ctx context.Context, input UserInput) error {
	if d == nil {
		return nil
	}
	var errs []error
	for _, handler := range d.afterUserInput {
		if err := handler.AfterUserInput(ctx, input); err != nil {
			errs = append(errs, &Error{Point: pointAfterUserInput, Cause: err})
		}
	}
	return errors.Join(errs...)
}

// BeforeRun 按注册顺序分发 Run 启动前置拦截钩子，遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeRun(ctx context.Context, start RunStart) error {
	if d == nil {
		return nil
	}
	for _, handler := range d.beforeRun {
		if err := handler.BeforeRun(ctx, start); err != nil {
			return &Error{Point: pointBeforeRun, Cause: err}
		}
	}
	return nil
}

// AfterRun 按注册顺序执行全部 Run 终态后置观察钩子，并通过 errors.Join 汇总全部错误。
func (d *Dispatcher) AfterRun(ctx context.Context, result RunResult) error {
	if d == nil || len(d.afterRun) == 0 {
		return nil
	}
	var errs []error
	for _, handler := range d.afterRun {
		if err := handler.AfterRun(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterRun, Cause: err})
		}
	}
	return errors.Join(errs...)
}

// BeforeModelRequest 按注册顺序分发单次模型请求前置拦截钩子，遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeModelRequest(ctx context.Context, call ModelCall) error {
	if d == nil {
		return nil
	}
	for _, handler := range d.beforeModelRequest {
		if err := handler.BeforeModelRequest(ctx, call); err != nil {
			return &Error{Point: pointBeforeModelRequest, Cause: err}
		}
	}
	return nil
}

// AfterModelRequest 按注册顺序执行全部单次模型请求后置观察钩子，并通过 errors.Join 汇总全部错误。
func (d *Dispatcher) AfterModelRequest(ctx context.Context, result ModelCallResult) error {
	if d == nil || len(d.afterModelRequest) == 0 {
		return nil
	}
	var errs []error
	for _, handler := range d.afterModelRequest {
		if err := handler.AfterModelRequest(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterModelRequest, Cause: err})
		}
	}
	return errors.Join(errs...)
}

// BeforeToolExecution 按注册顺序分发单个工具执行前置拦截钩子，遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeToolExecution(ctx context.Context, call ToolCall) error {
	if d == nil {
		return nil
	}
	for _, handler := range d.beforeToolExecution {
		if err := handler.BeforeToolExecution(ctx, call); err != nil {
			return &Error{Point: pointBeforeToolExecution, Cause: err}
		}
	}
	return nil
}

// AfterToolExecution 按注册顺序执行全部单个工具执行后置观察钩子，并通过 errors.Join 汇总全部错误。
func (d *Dispatcher) AfterToolExecution(ctx context.Context, result ToolCallResult) error {
	if d == nil || len(d.afterToolExecution) == 0 {
		return nil
	}
	var errs []error
	for _, handler := range d.afterToolExecution {
		if err := handler.AfterToolExecution(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterToolExecution, Cause: err})
		}
	}
	return errors.Join(errs...)
}

// BeforeCompression 按注册顺序分发上下文压缩前置拦截钩子，遇首个非 nil 错误立即中止。
func (d *Dispatcher) BeforeCompression(ctx context.Context, compression Compression) error {
	if d == nil {
		return nil
	}
	for _, handler := range d.beforeCompression {
		if err := handler.BeforeCompression(ctx, compression); err != nil {
			return &Error{Point: pointBeforeCompression, Cause: err}
		}
	}
	return nil
}

// AfterCompression 按注册顺序执行全部上下文压缩后置观察钩子，并通过 errors.Join 汇总全部错误。
func (d *Dispatcher) AfterCompression(ctx context.Context, result CompressionResult) error {
	if d == nil || len(d.afterCompression) == 0 {
		return nil
	}
	var errs []error
	for _, handler := range d.afterCompression {
		if err := handler.AfterCompression(ctx, result); err != nil {
			errs = append(errs, &Error{Point: pointAfterCompression, Cause: err})
		}
	}
	return errors.Join(errs...)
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
