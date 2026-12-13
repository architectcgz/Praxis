package bindings

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"praxis/core"
)

const fallbackMarshaledError = `{"code":"generic.internal_error"}`

// bindingError 是绑定层对外唯一返回的安全错误：
// Error() 仅输出稳定错误码，防止 Wails RuntimeError.message 泄露任何内部诊断细节；
// 受控 Failure 载荷由 marshalBindingError 编码写入 RuntimeError.cause。
type bindingError struct {
	failure core.Failure
}

func (e *bindingError) Error() string {
	if e == nil || e.failure.Code == "" {
		return string(core.ErrInternal)
	}
	return e.failure.Code
}

// wrapBindingError 将后端错误收敛为脱敏 *bindingError，并在绑定消费边界按需记录一次诊断日志。
func wrapBindingError(err error) error {
	if err == nil {
		return nil
	}
	if existing, ok := errors.AsType[*bindingError](err); ok && existing != nil {
		return existing
	}
	failure := failureFromError(err)
	if failure.Code == string(core.ErrInternal) {
		slog.Error("binding call failed", "code", failure.Code, "error", err)
	} else {
		slog.Warn("binding call rejected", "code", failure.Code, "error", err)
	}
	return &bindingError{failure: failure}
}

// wrapStartupError 将启动阶段已落盘的 startupErr 转换为安全错误，避免前端轮询期间重复刷日志。
func wrapStartupError(err error) error {
	if err == nil {
		return nil
	}
	if existing, ok := errors.AsType[*bindingError](err); ok && existing != nil {
		return existing
	}
	return &bindingError{failure: failureFromError(err)}
}

// marshalBindingError 作为每个 Wails 服务的 ServiceOptions.MarshalError，
// 始终返回受控 core.Failure JSON，写入前端 RuntimeError.cause。
func marshalBindingError(err error) []byte {
	var failure core.Failure
	if existing, ok := errors.AsType[*bindingError](err); ok && existing != nil {
		failure = existing.failure
	} else {
		failure = failureFromError(err)
	}
	raw, marshalErr := json.Marshal(failure)
	if marshalErr != nil {
		return []byte(fallbackMarshaledError)
	}
	return raw
}

func failureFromError(err error) core.Failure {
	if err == nil {
		return core.Failure{Code: string(core.ErrInternal)}
	}
	if coreErr, ok := errors.AsType[*core.Error](err); ok && coreErr != nil {
		failure := coreErr.Failure()
		if failure.Code == "" {
			return core.Failure{Code: string(core.ErrInternal)}
		}
		return failure
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.Failure{Code: string(core.ErrRequestTimeout)}
	}
	if errors.Is(err, context.Canceled) {
		return core.Failure{Code: string(core.ErrRequestCanceled)}
	}
	return core.Failure{Code: string(core.ErrInternal)}
}
