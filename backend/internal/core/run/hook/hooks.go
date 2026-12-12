// Package hook 定义内核主操作前后 5 组对称扩展切入点与无锁顺序分发器。
// 所有入参均为纯业务值传递，不暴露可变共享切片或运行期主对象指针，仅依赖 backend/core 与标准库。
package hook

import (
	"context"
	"fmt"

	"praxis/core"
)

// Error 标记扩展钩子回调失败，便于调用边界与参数、模型、工具及存储错误区分。
type Error struct {
	Point string
	Cause error
}

// Error 返回仅供内部诊断日志记录的英文错误描述。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause == nil {
		return fmt.Sprintf("%s hook failed", e.Point)
	}
	return fmt.Sprintf("%s hook: %v", e.Point, e.Cause)
}

// Unwrap 暴露底层钩子失败根因，支持 errors.Is 与 errors.AsType 错误链判定。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// InputRejection 仅供输入检查明确拒绝时使用，Message 必须是专为用户编写的非敏感纯文本。
type InputRejection struct {
	Message string
}

func (InputRejection) Error() string { return string(core.ErrInputRejected) }

// UserInput 在检查与提交后观察时共享同一份原文，不允许处理器改写。
type UserInput struct {
	ProjectID string
	SessionID string
	AgentID   string
	RunID     string
	Prompt    string
	First     bool
}

// BeforeUserInputHook 在用户输入落盘前检查，首错即拒绝本次提交。
type BeforeUserInputHook interface {
	BeforeUserInput(ctx context.Context, input UserInput) error
}

// AfterUserInputHook 只观察已经刷盘的主代理用户消息，子代理指令不进入此处。
type AfterUserInputHook interface {
	AfterUserInput(ctx context.Context, input UserInput) error
}

// RunStart 描述即将启动的单次主代理或子代理 Run 只读快照。
type RunStart struct {
	ProjectID string
	SessionID string
	AgentID   string
	RunID     string
	Role      core.AgentRole
	Model     core.ModelChoice
}

// RunResult 描述已完成终态结算的 Run 结果与本次消耗统计。
type RunResult struct {
	ProjectID   string
	Role        core.AgentRole
	Committed   bool
	Totals      core.AgentTotals
	UserInput   string
	FinalOutput string
	SessionID   string
	AgentID     string
	RunID       string
	Outcome     core.RunOutcome
	FailureCode core.ErrorCode
	Stats       core.RunStats
}

// BeforeRunHook 在正式启动后、构建模型上下文前执行，失败仍需结算。
type BeforeRunHook interface {
	BeforeRun(ctx context.Context, start RunStart) error
}

// AfterRunHook 在 Run 终态结算后执行只读观察。
type AfterRunHook interface {
	AfterRun(ctx context.Context, result RunResult) error
}

// ModelCall 描述单次实际模型请求尝试的只读元数据。
type ModelCall struct {
	SessionID  string
	AgentID    string
	RunID      string
	TurnID     string
	RequestID  string
	Stage      core.ModelRequestStage
	RetryCount int
	Model      core.ModelChoice
}

// ModelCallResult 描述单次模型请求结束后的只读观察结果。
type ModelCallResult struct {
	ModelCall
	StopReason  core.StopReason
	OutputBytes int
	Timing      core.Timing
	Usage       core.Usage
	Err         error
}

// BeforeModelRequestHook 在单次模型请求发起前执行前置拦截。
type BeforeModelRequestHook interface {
	BeforeModelRequest(ctx context.Context, call ModelCall) error
}

// AfterModelRequestHook 在单次模型请求结束后执行只读观察。
type AfterModelRequestHook interface {
	AfterModelRequest(ctx context.Context, result ModelCallResult) error
}

// ToolCall 描述已通过禁用检查、参数冻结与审批门控的单个工具调用只读快照。
type ToolCall struct {
	SessionID string
	AgentID   string
	RunID     string
	TurnID    string
	CallID    string
	Name      string
	Input     string
}

// ToolCallResult 描述单个工具执行完毕后的只读结果摘要。
type ToolCallResult struct {
	ToolCall
	ErrorCode core.ErrorCode
	Timing    core.Timing
	Err       error
}

// BeforeToolExecutionHook 在工具通过权限与审批门控后、正式执行前执行前置拦截。
type BeforeToolExecutionHook interface {
	BeforeToolExecution(ctx context.Context, call ToolCall) error
}

// AfterToolExecutionHook 在单个工具真实回执定型后执行只读观察。
type AfterToolExecutionHook interface {
	AfterToolExecution(ctx context.Context, result ToolCallResult) error
}

// Compression 描述触发上下文自动压缩前的历史窗口规模与估算用量。
type Compression struct {
	SessionID       string
	AgentID         string
	RunID           string
	RecordCount     int
	EstimatedTokens int
}

// CompressionResult 描述上下文压缩结束后的只读观察结果。
type CompressionResult struct {
	Compression
	SummaryTokens int
	Changed       bool
	Err           error
}

// BeforeCompressionHook 在触发上下文压缩前执行前置拦截。
type BeforeCompressionHook interface {
	BeforeCompression(ctx context.Context, compression Compression) error
}

// AfterCompressionHook 在上下文压缩结束后执行只读观察。
type AfterCompressionHook interface {
	AfterCompression(ctx context.Context, result CompressionResult) error
}
