// Package core 定义跨层共享的领域模型、流式事件、转录记录与结构化应用错误，仅依赖 Go 标准库。
package core

import (
	"context"
	"errors"
	"fmt"
)

// ErrorKind 表示跨层共享的错误分类，支持通过 errors.Is 直接匹配。
type ErrorKind string

// Error 实现 error 接口，便于直接使用 errors.Is(err, core.ErrNotFound)。
func (k ErrorKind) Error() string {
	return string(k)
}

const (
	ErrInvalidInput ErrorKind = "invalid_input"
	ErrUnauthorized ErrorKind = "unauthorized"
	ErrNotFound     ErrorKind = "not_found"
	ErrBusy         ErrorKind = "busy"
	ErrCancelled    ErrorKind = "cancelled"
	ErrTimeout      ErrorKind = "timeout"
	ErrUpstream     ErrorKind = "upstream"
	ErrInternal     ErrorKind = "internal"
)

// AppError 封装带错误分类、面向终端用户的安全提示与内部诊断根因的结构化错误。
type AppError struct {
	Kind        ErrorKind
	UserMessage string
	Cause       error
}

// NewError 构造新的结构化应用错误；cause 仅用于内部日志与错误链，不直接暴露给用户。
func NewError(kind ErrorKind, userMessage string, cause error) *AppError {
	return &AppError{
		Kind:        kind,
		UserMessage: userMessage,
		Cause:       cause,
	}
}

// WrapError 包装已有错误并赋予分类与用户提示；cause 为 nil 时返回 nil。
// 当 userMessage 为空且底层错误已携带用户提示时，保留底层用户提示。
func WrapError(kind ErrorKind, userMessage string, cause error) *AppError {
	if cause == nil {
		return nil
	}
	if userMessage == "" {
		if existing, ok := errors.AsType[*AppError](cause); ok && existing != nil {
			userMessage = existing.UserMessage
		}
	}
	return &AppError{
		Kind:        kind,
		UserMessage: userMessage,
		Cause:       cause,
	}
}

// Error 返回仅供内部日志与调试记录的英文错误描述。
func (e *AppError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		if e.Kind != "" {
			return fmt.Sprintf("%s: %s", e.Kind, e.Cause.Error())
		}
		return e.Cause.Error()
	}
	return string(e.Kind)
}

// Unwrap 暴露内部诊断根因以支持标准库 errors.Is 与 errors.AsType。
func (e *AppError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is 支持按 ErrorKind 或同分类 *AppError 匹配错误链。
func (e *AppError) Is(target error) bool {
	if e == nil {
		return false
	}
	if kind, ok := target.(ErrorKind); ok {
		return e.Kind == kind
	}
	if other, ok := target.(*AppError); ok {
		return other != nil && e.Kind == other.Kind
	}
	return false
}

// ErrorKindOf 提取错误链的分类；识别 context 取消与超时，其余未分类错误归为 ErrInternal。
func ErrorKindOf(err error) ErrorKind {
	if err == nil {
		return ""
	}
	if appErr, ok := errors.AsType[*AppError](err); ok && appErr != nil && appErr.Kind != "" {
		return appErr.Kind
	}
	if errors.Is(err, context.Canceled) {
		return ErrCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return ErrInternal
}

// UserMessageOf 返回适合直接向用户展示的安全中文提示，绝不回显原始底层错误文本。
func UserMessageOf(err error) string {
	if err == nil {
		return ""
	}
	if appErr, ok := errors.AsType[*AppError](err); ok && appErr != nil && appErr.UserMessage != "" {
		return appErr.UserMessage
	}
	switch ErrorKindOf(err) {
	case ErrInvalidInput:
		return "输入参数不合法，请检查后重试。"
	case ErrUnauthorized:
		return "当前操作未获授权。"
	case ErrNotFound:
		return "未找到对应的资源或记录。"
	case ErrBusy:
		return "当前正在处理其他任务，请稍后再试。"
	case ErrCancelled:
		return "操作已取消。"
	case ErrTimeout:
		return "操作超时，请稍后重试。"
	case ErrUpstream:
		return "上游服务暂时不可用，请稍后重试。"
	default:
		return "系统内部发生异常，请稍后重试或查看日志。"
	}
}
