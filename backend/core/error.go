package core

import (
	"errors"
	"fmt"
)

// ErrorCode 是跨层、跨宿主与持久化共享的稳定错误码。
type ErrorCode string

// Error 实现 error 接口，便于通过 errors.Is 直接按错误码匹配。
func (c ErrorCode) Error() string {
	return string(c)
}

// 组 A：宿主 / RPC 传输与通用业务码。
const (
	ErrInvalidRequest           ErrorCode = "invalid_request"
	ErrBindingUnavailable       ErrorCode = "binding_unavailable"
	ErrRequestCanceled          ErrorCode = "request_canceled"
	ErrRequestTimeout           ErrorCode = "request_timeout"
	ErrApplicationStartupFailed ErrorCode = "application.startup_failed"
	ErrInvalidValue             ErrorCode = "generic.invalid_value"
	ErrNotFound                 ErrorCode = "generic.not_found"
	ErrInternal                 ErrorCode = "generic.internal_error"
	ErrInputRejected            ErrorCode = "input.rejected"
	ErrConflict                 ErrorCode = "request.conflict"
	ErrStorageError             ErrorCode = "execution.storage_error"
	ErrProviderError            ErrorCode = "execution.provider_error"
	ErrContractError            ErrorCode = "execution.contract_error"
)

// 组 B：领域与数据状态码。
const (
	ErrConfigurationReadFailed    ErrorCode = "configuration.read_failed"
	ErrConfigurationInvalid       ErrorCode = "configuration.invalid"
	ErrProjectInvalid             ErrorCode = "project.invalid"
	ErrAgentExecuting             ErrorCode = "agent.executing"
	ErrModelNotConfigured         ErrorCode = "model.not_configured"
	ErrStorageIncompatibleVersion ErrorCode = "storage.incompatible_version"
	ErrStorageCorrupted           ErrorCode = "storage.corrupted"
)

// 组 C：Run 终态与模型请求失败码（request_canceled 复用组 A 的 ErrRequestCanceled）。
const (
	ErrExecutionTimeout       ErrorCode = "execution_timeout"
	ErrExecutionProviderError ErrorCode = "execution_provider_error"
	ErrExecutionResourceLimit ErrorCode = "execution_resource_limit"
	ErrExecutionStorageError  ErrorCode = "execution_storage_error"
	ErrExecutionContractError ErrorCode = "execution_contract_error"
	ErrExecutionInterrupted   ErrorCode = "execution_interrupted"
	ErrExecutionCancelled     ErrorCode = "execution_cancelled"
	ErrExecutionFailed        ErrorCode = "execution_failed"
)

// 组 D：工具回执失败码。
const (
	ErrInvalidToolCall      ErrorCode = "invalid_tool_call"
	ErrToolNotAvailable     ErrorCode = "tool_not_available"
	ErrToolExecutionFailed  ErrorCode = "tool_execution_failed"
	ErrToolTimeout          ErrorCode = "tool_timeout"
	ErrToolInterrupted      ErrorCode = "tool_interrupted"
	ErrToolOutputSaveFailed ErrorCode = "tool_output_save_failed"
	ErrToolRiskDenied       ErrorCode = "tool_risk_denied"
	ErrToolApprovalDenied   ErrorCode = "tool_approval_denied"
)

// ToolInterruptReason 标识 tool_interrupted 错误的结构化中断原因，严格对齐 contract-error-protocol。
type ToolInterruptReason string

const (
	ToolInterruptCanceled    ToolInterruptReason = "canceled"
	ToolInterruptInterrupted ToolInterruptReason = "interrupted"
	ToolInterruptUnconfirmed ToolInterruptReason = "unconfirmed"
)

// 错误参数白名单键常量，严格对齐 contract-error-protocol。
const (
	ErrParamField      = "field"
	ErrParamReason     = "reason"
	ErrParamResource   = "resource"
	ErrParamMessage    = "message" // 仅用于 input.rejected 的受控纯文本提示
	ErrParamHTTPStatus = "httpStatus"
	ErrParamPath       = "path"
	ErrParamOffset     = "offset"
	ErrParamProviderID = "providerId"
	ErrParamModelID    = "modelId"
	ErrParamVersion    = "version"
	ErrParamStage      = "stage"
	ErrParamLimit      = "limit"
)

// Error 是后端内部结构化错误载体，支持 errors.Is 与 errors.AsType，不携带面向展示的自由文案。
type Error struct {
	Code   ErrorCode
	Params map[string]any
	Cause  error
}

// NewError 构造带受控参数与诊断根因的结构化错误。
func NewError(code ErrorCode, params map[string]any, cause error) *Error {
	return &Error{
		Code:   code,
		Params: params,
		Cause:  cause,
	}
}

// Error 返回仅供内部诊断日志记录的英文错误描述。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		if e.Code != "" {
			return fmt.Sprintf("%s: %s", e.Code, e.Cause.Error())
		}
		return e.Cause.Error()
	}
	return string(e.Code)
}

// Unwrap 暴露内部诊断根因，配合标准库错误链使用。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is 支持按 ErrorCode 或同码 *Error 匹配错误链。
func (e *Error) Is(target error) bool {
	if e == nil {
		return false
	}
	if code, ok := target.(ErrorCode); ok {
		return e.Code == code
	}
	if other, ok := target.(*Error); ok {
		return other != nil && e.Code == other.Code
	}
	return false
}

// Failure 将内部错误转换为对外与持久化统一使用的 Failure 值。
func (e *Error) Failure() Failure {
	if e == nil {
		return Failure{}
	}
	return Failure{
		Code:   string(e.Code),
		Params: e.Params,
	}
}

// CodeOf 提取错误链中首个 *Error 的稳定错误码；不存在时返回空字符串。
func CodeOf(err error) ErrorCode {
	if target, ok := errors.AsType[*Error](err); ok && target != nil {
		return target.Code
	}
	return ""
}

// ParamsOf 提取错误链中首个 *Error 的参数；不存在时返回 nil。
func ParamsOf(err error) map[string]any {
	if target, ok := errors.AsType[*Error](err); ok && target != nil {
		return target.Params
	}
	return nil
}
