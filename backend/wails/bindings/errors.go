package bindings

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"unicode/utf8"

	"praxis/core"
)

const fallbackMarshaledError = `{"code":"generic.internal_error"}`

// bindingError 是绑定层对外唯一返回的安全错误：
// Error() 仅输出稳定错误码，防止 Wails RuntimeError.message 泄露任何内部诊断细节；
// 受控白名单载荷由 marshalBindingError 编码写入 RuntimeError.cause。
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
	failure := sanitizeFailure(failureFromError(err))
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
	return &bindingError{failure: sanitizeFailure(failureFromError(err))}
}

// marshalBindingError 作为每个 Wails 服务的 ServiceOptions.MarshalError，
// 始终返回合法的白名单 core.Failure JSON，写入前端 RuntimeError.cause。
func marshalBindingError(err error) []byte {
	var failure core.Failure
	if existing, ok := errors.AsType[*bindingError](err); ok && existing != nil {
		failure = sanitizeFailure(existing.failure)
	} else {
		failure = sanitizeFailure(failureFromError(err))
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
		return coreErr.Failure()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.Failure{Code: string(core.ErrRequestTimeout)}
	}
	if errors.Is(err, context.Canceled) {
		return core.Failure{Code: string(core.ErrRequestCanceled)}
	}
	return core.Failure{Code: string(core.ErrInternal)}
}

// sanitizeFailure 按 contract-error-protocol 参数白名单严格裁剪失败载荷；
// params.message 仅允许用于 input.rejected 且须为有效非空 UTF-8 纯文本。
func sanitizeFailure(failure core.Failure) core.Failure {
	code := failure.Code
	if code == "" {
		code = string(core.ErrInternal)
	}
	if len(failure.Params) == 0 {
		return core.Failure{Code: code}
	}

	params := make(map[string]any, len(failure.Params))
	for key, value := range failure.Params {
		if value == nil {
			continue
		}
		if !isAllowedFailureParam(code, key, value) {
			continue
		}
		params[key] = value
	}
	if len(params) == 0 {
		return core.Failure{Code: code}
	}
	return core.Failure{
		Code:   code,
		Params: params,
	}
}

func sanitizeFailurePtr(failure *core.Failure) *core.Failure {
	if failure == nil {
		return nil
	}
	return new(sanitizeFailure(*failure))
}

func isAllowedFailureParam(code, key string, value any) bool {
	switch key {
	case core.ErrParamField,
		core.ErrParamReason,
		core.ErrParamResource,
		core.ErrParamPath,
		core.ErrParamProviderID,
		core.ErrParamModelID,
		core.ErrParamStage:
		str, ok := value.(string)
		return ok && str != "" && utf8.ValidString(str)

	case core.ErrParamMessage:
		if code != string(core.ErrInputRejected) {
			return false
		}
		str, ok := value.(string)
		return ok && str != "" && utf8.ValidString(str)

	case core.ErrParamHTTPStatus,
		core.ErrParamOffset,
		core.ErrParamVersion,
		core.ErrParamLimit:
		switch value.(type) {
		case int, int32, int64, uint, uint32, uint64, float64:
			return true
		default:
			return false
		}

	default:
		return false
	}
}
