// Package tools 定义 Provider 中立的工具协议、注册表、授权工具集、内置目录工具、主子协作工具与输出转存。
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
)

// InlineResultBytes 是所有内置工具与工具批执行器共享的回执编码后内联字节上限（超限自动溢盘转存）。
const InlineResultBytes = 50 * 1024

// 内置工具稳定名称常量。
const (
	ToolNameListTools               = "list_tools"
	ToolNameLoadTools               = "load_tools"
	ToolNameReadFile                = "read_file"
	ToolNameSearchFiles             = "search_files"
	ToolNameApplyPatch              = "apply_patch"
	ToolNameBash                    = "bash"
	ToolNamePowerShell              = "powershell"
	ToolNameWebFetch                = "web_fetch"
	ToolNameMemoryRead              = "memory_read"
	ToolNameMemoryWrite             = "memory_write"
	ToolNameMemorySearch            = "memory_search"
	ToolNameScheduleCreate          = "schedule_create"
	ToolNameScheduleList            = "schedule_list"
	ToolNameScheduleDelete          = "schedule_delete"
	ToolNameListSubagents           = "list_subagents"
	ToolNameStartSubagent           = "start_subagent"
	ToolNameWaitSubagent            = "wait_subagent"
	ToolNameListSubagentDefinitions = "list_subagent_definitions"
	ToolNameCancelSubagent          = "cancel_subagent"
	ToolNameReportToMain            = "report_to_main"
)

// ToolDefinition 是 Provider 中立的模型可见工具定义，发布后只读共享。
type ToolDefinition struct {
	Name              string
	Description       string
	InputSchema       json.RawMessage
	InputSchemaObject map[string]any
}

func newStaticToolDefinition(name, description string, inputSchema json.RawMessage) ToolDefinition {
	return ToolDefinition{
		Name:              name,
		Description:       description,
		InputSchema:       inputSchema,
		InputSchemaObject: decodeStaticSchemaObject(inputSchema),
	}
}

// decodeStaticSchemaObject 在内置工具构造期一次性解码静态 JSON Schema 对象，消除模型编码热路径重复反序列化。
func decodeStaticSchemaObject(raw json.RawMessage) map[string]any {
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		panic(fmt.Sprintf("decode static tool input schema: %v", err))
	}
	if object == nil {
		panic("static tool input schema must be a JSON object")
	}
	return object
}

// ToolResult 是工具执行产出的结构化回执。
// Error 非空时由结构化错误码驱动状态与展示，Text 供模型理解并自我修正；
// Cause 仅用于内部 Hook 与诊断日志，绝不透给模型、历史或前端。
type ToolResult struct {
	Text        string
	Error       *core.Failure
	Cause       error
	LoadedTools []string
}

const toolCanceledMessage = "Tool execution was canceled."

// NewToolSuccess 构造成功的工具执行回执。
func NewToolSuccess(text string) ToolResult {
	return ToolResult{
		Text: text,
	}
}

// NewToolFailure 构造带结构化失败码的可恢复工具错误回执。
// message 仅允许可操作的安全提示；为空时仅保留结构化错误码，绝不传入原始 cause。
func NewToolFailure(failure core.Failure, message string) ToolResult {
	encoded, _ := json.Marshal(struct {
		Error   string `json:"error"`
		Message string `json:"message,omitempty"`
	}{
		Error:   failure.Code,
		Message: message,
	})
	return ToolResult{
		Text:  string(encoded),
		Error: &failure,
	}
}

// NewToolInterrupted 构造 tool_interrupted 结构化回执，cause 仅用于内部诊断与 Hook 观测。
func NewToolInterrupted(reason core.ToolInterruptReason, message string, cause error) ToolResult {
	result := NewToolFailure(
		core.Failure{
			Code:   string(core.ErrToolInterrupted),
			Params: map[string]any{core.ErrParamReason: string(reason)},
		},
		message,
	)
	result.Cause = cause
	return result
}

// CallError 是工具准备或校验阶段的轻量结构化业务错误。
// Failure 与 Message 仅含受控参数与可操作的安全提示；Cause 仅用于内部诊断，绝不透给模型、历史或前端。
type CallError struct {
	Failure core.Failure
	Message string
	Cause   error
}

// Error 返回仅供内部诊断使用的错误描述。
func (e *CallError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Failure.Code, e.Cause)
	}
	return e.Failure.Code
}

// Unwrap 暴露内部诊断根因。
func (e *CallError) Unwrap() error { return e.Cause }

// Result 将结构化业务错误转为最终 ToolResult。
func (e *CallError) Result() ToolResult {
	result := NewToolFailure(e.Failure, e.Message)
	result.Cause = e.Cause
	return result
}

// jsonResult 将成功的结构化值编码为 JSON 工具回执。
func jsonResult(value any) ToolResult {
	payload, err := json.Marshal(value)
	if err != nil {
		return toolExecutionFailedResult("Failed to encode tool output.", err)
	}
	return NewToolSuccess(string(payload))
}

// Environment 是单次工具执行的只读身份与目录边界；OutputDirectory 仅归当前会话私有。
type Environment struct {
	AgentID         string
	RunID           string
	WorkDir         string
	OutputDirectory string
	CallID          string
}

// PreparedCall 封装准备阶段冻结的 JSON 输入与强类型执行闭包。
// Input 为规范化并冻结后的 JSON 原文，与 Execute 捕获的参数严格一致，审批与执行不再二次解析。
// Execute 始终产出最终业务回执（含成功、可恢复失败与外层取消中断），不再额外返回 error。
type PreparedCall struct {
	Input   json.RawMessage
	Execute func(context.Context) ToolResult
}

// Tool 定义两阶段工具协议：先解码校验并冻结参数（B5），审批放行后再于副作用边界实检执行（B6）。
type Tool interface {
	// Definition 返回只读共享的工具元数据定义，调用方不得原地修改。
	Definition() ToolDefinition
	// NewArguments 返回带业务默认值的独立非 nil 参数结构体指针，供编排层严格解码模型输入。
	NewArguments() any
	// Prepare 接收已解码参数，完成业务校验、路径规范化并冻结 PreparedCall，不得产生副作用。
	Prepare(args any, env Environment) (PreparedCall, *CallError)
}

// RolePolicy 声明工具适用的 Agent 角色；未声明的工具默认同时适用于主代理与子代理。
type RolePolicy interface {
	AppliesTo(core.AgentRole) bool
}

// AppliesToRole 判断工具是否适用于指定 Agent 角色。
func AppliesToRole(value Tool, role core.AgentRole) bool {
	policy, ok := value.(RolePolicy)
	return !ok || policy.AppliesTo(role)
}

// ReadOnlyTool 声明工具是否只读无副作用；未声明的工具默认视为有副作用并串行执行。
type ReadOnlyTool interface {
	ReadOnly() bool
}

// IsReadOnly 判断工具是否声明为只读。
func IsReadOnly(value Tool) bool {
	capability, ok := value.(ReadOnlyTool)
	return ok && capability.ReadOnly()
}

// InitialExposure 声明工具是否初始直出；未声明的工具默认延迟加载。
type InitialExposure interface {
	ExposeInitially() bool
}

// ExposeInitially 判断工具是否在首轮直接暴露给模型。
func ExposeInitially(value Tool) bool {
	policy, ok := value.(InitialExposure)
	return ok && policy.ExposeInitially()
}

// ApprovalPolicy 声明工具是否需要审批；未声明的工具默认受审批策略约束。
type ApprovalPolicy interface {
	RequiresApproval() bool
}

// RequiresApproval 判断工具是否需要主代理审批门控。
func RequiresApproval(value Tool) bool {
	policy, ok := value.(ApprovalPolicy)
	return !ok || policy.RequiresApproval()
}

// DelegationPolicy 声明工具是否允许委派给子代理；未声明的工具默认不可委派。
type DelegationPolicy interface {
	Delegatable() bool
}

// IsDelegatable 判断工具是否满足子代理最小只读免审批委派条件。
func IsDelegatable(value Tool) bool {
	policy, ok := value.(DelegationPolicy)
	if !ok || !policy.Delegatable() {
		return false
	}
	return IsReadOnly(value) && !RequiresApproval(value) && AppliesToRole(value, core.AgentRoleSubagent)
}

// Function 提供强类型工具声明与两阶段准备适配，零值默认延迟、串行、受审批且不可委派。
type Function[Arguments any] struct {
	Name              string
	Description       string
	InputSchema       json.RawMessage
	InputSchemaObject map[string]any
	Role              core.AgentRole
	IsReadOnly        bool
	SkipApproval      bool
	InitiallyExposed  bool
	AllowDelegation   bool

	DefaultArguments func() Arguments
	PrepareArguments func(Arguments, Environment) (Arguments, *CallError)
	Execute          func(context.Context, Arguments, Environment) ToolResult
}

func (t Function[Arguments]) Definition() ToolDefinition {
	return ToolDefinition{
		Name:              t.Name,
		Description:       t.Description,
		InputSchema:       t.InputSchema,
		InputSchemaObject: t.InputSchemaObject,
	}
}

func (t Function[Arguments]) AppliesTo(role core.AgentRole) bool {
	return t.Role == "" || t.Role == role
}

func (t Function[Arguments]) ReadOnly() bool { return t.IsReadOnly }

func (t Function[Arguments]) ExposeInitially() bool { return t.InitiallyExposed }

func (t Function[Arguments]) RequiresApproval() bool { return !t.SkipApproval }

func (t Function[Arguments]) Delegatable() bool { return t.AllowDelegation }

func (t Function[Arguments]) NewArguments() any {
	if t.DefaultArguments != nil {
		return new(t.DefaultArguments())
	}
	return new(Arguments)
}

func (t Function[Arguments]) Prepare(arguments any, env Environment) (PreparedCall, *CallError) {
	typed, ok := arguments.(*Arguments)
	if !ok || typed == nil {
		return PreparedCall{}, invalidToolCallError(
			"",
			"invalid",
			"The tool call arguments are invalid.",
			errors.New("tool arguments type mismatch"),
		)
	}
	args := *typed
	if t.PrepareArguments != nil {
		var prepErr *CallError
		args, prepErr = t.PrepareArguments(args, env)
		if prepErr != nil {
			return PreparedCall{}, prepErr
		}
	}
	frozen, err := json.Marshal(args)
	if err != nil {
		return PreparedCall{}, invalidToolCallError(
			"",
			"invalid",
			"The tool call arguments could not be normalized.",
			fmt.Errorf("marshal frozen tool arguments: %w", err),
		)
	}
	return PreparedCall{
		Input: frozen,
		Execute: func(ctx context.Context) ToolResult {
			return t.Execute(ctx, args, env)
		},
	}, nil
}

func invalidToolCallError(field, reason, message string, cause error) *CallError {
	var params map[string]any
	if field != "" || reason != "" {
		params = make(map[string]any, 2)
		if field != "" {
			params[core.ErrParamField] = field
		}
		if reason != "" {
			params[core.ErrParamReason] = reason
		}
	}
	return &CallError{
		Failure: core.Failure{
			Code:   string(core.ErrInvalidToolCall),
			Params: params,
		},
		Message: message,
		Cause:   cause,
	}
}

func toolNotAvailableError(reason, message string, cause error) *CallError {
	var params map[string]any
	if reason != "" {
		params = map[string]any{core.ErrParamReason: reason}
	}
	return &CallError{
		Failure: core.Failure{
			Code:   string(core.ErrToolNotAvailable),
			Params: params,
		},
		Message: message,
		Cause:   cause,
	}
}

func toolExecutionFailedError(message string, cause error) *CallError {
	return &CallError{
		Failure: core.Failure{Code: string(core.ErrToolExecutionFailed)},
		Message: message,
		Cause:   cause,
	}
}

func toolExecutionFailedResult(message string, cause error) ToolResult {
	result := NewToolFailure(core.Failure{Code: string(core.ErrToolExecutionFailed)}, message)
	result.Cause = cause
	return result
}

func toolTimeoutResult(message string, cause error) ToolResult {
	result := NewToolFailure(core.Failure{Code: string(core.ErrToolTimeout)}, message)
	result.Cause = cause
	return result
}

type pathKind uint8

const (
	pathKindFile pathKind = iota + 1
	pathKindDir
	pathKindFileOrDir
)

// preparePath 是所有内置工具在 Prepare 阶段共用的路径规范化入口（纯词法处理，不访问磁盘）。
// 流程：
// 1. 空白检查：defaultToBase 为 true 时将空路径回退为 "."（即 baseDir），否则返回必填参数错误；
// 2. 词法归一化：调用 platform.NormalizePath 统一 / 与 \，将相对路径锚定至 baseDir，绝对路径直接 Clean；
// 3. 映射错误为组 D invalid_tool_call，成功返回的绝对路径由外层 Function.Prepare 冻结供审批与执行复用。
func preparePath(baseDir, rawPath string, defaultToBase bool) (string, *CallError) {
	if strings.TrimSpace(rawPath) == "" {
		if !defaultToBase {
			return "", invalidToolCallError("path", "required", "Path is required.", nil)
		}
		rawPath = "."
	}
	normalized, err := platform.NormalizePath(baseDir, rawPath)
	if err != nil {
		return "", invalidToolCallError("path", "invalid", "Path is invalid.", err)
	}
	return normalized, nil
}

// statTarget 是所有内置工具在 Execute 阶段共用的磁盘实检入口（跟随符号链接，紧贴实际 I/O 前执行）。
// 流程：
// 1. 调用 os.Stat 读取真实元信息，将不存在、权限不足与其他 OS 错误映射为 tool_execution_failed；
// 2. 按 want 核验目标形态（普通文件 / 目录 / 普通文件或目录），拦截目录误读或 FIFO 等特殊文件；
// 3. 直接返回 os.FileInfo 供调用方复用（如权限位、是否为目录），避免重复系统调用。
func statTarget(targetPath string, want pathKind) (os.FileInfo, *CallError) {
	info, err := os.Stat(targetPath)
	if err != nil {
		cause := fmt.Errorf("inspect path: %w", err)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, toolExecutionFailedError("The requested path does not exist.", cause)
		case errors.Is(err, os.ErrPermission):
			return nil, toolExecutionFailedError("Permission denied while accessing the requested path.", cause)
		default:
			return nil, toolExecutionFailedError("Failed to inspect the requested path.", cause)
		}
	}
	switch want {
	case pathKindFile:
		if !info.Mode().IsRegular() {
			return nil, invalidToolCallError(
				"path",
				"invalid",
				"Path must refer to a regular file.",
				platform.ErrNotRegularFile,
			)
		}
	case pathKindDir:
		if !info.IsDir() {
			return nil, notDirectoryPathError()
		}
	case pathKindFileOrDir:
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, invalidToolCallError(
				"path",
				"invalid",
				"Path must be a regular file or directory.",
				errors.New("path must be a regular file or directory"),
			)
		}
	}
	return info, nil
}

func notDirectoryPathError() *CallError {
	return invalidToolCallError(
		"path",
		"not_directory",
		"Path must refer to a directory.",
		platform.ErrNotDirectory,
	)
}
