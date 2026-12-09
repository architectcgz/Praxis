// Package tools 定义 Provider 中立的工具协议、注册表、授权工具集、内置目录工具、主子协作工具与输出转存。
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
)

// 内置工具稳定名称常量。
const (
	ToolNameListTools               = "list_tools"
	ToolNameLoadTools               = "load_tools"
	ToolNameReadFile                = "read_file"
	ToolNameSearchFiles             = "search_files"
	ToolNameApplyPatch              = "apply_patch"
	ToolNameBash                    = "bash"
	ToolNameListSubagents           = "list_subagents"
	ToolNameStartSubagent           = "start_subagent"
	ToolNameWaitSubagent            = "wait_subagent"
	ToolNameListSubagentDefinitions = "list_subagent_definitions"
	ToolNameCancelSubagent          = "cancel_subagent"
	ToolNameReportToMain            = "report_to_main"
)

// ToolDefinition 是 Provider 中立的模型可见工具定义，发布后只读共享。
type ToolDefinition struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// ToolResult 是工具执行产出的结构化回执。
// Error 非空时由结构化错误码驱动状态与展示，Text 供模型理解并自我修正。
type ToolResult struct {
	Text        string
	Error       *core.Failure
	SideEffect  bool
	LoadedTools []string
}

// NewToolSuccess 构造成功的工具执行回执。
func NewToolSuccess(text string) ToolResult {
	return ToolResult{
		Text: text,
	}
}

// NewToolFailure 构造带结构化失败码的可恢复工具错误回执。
// message 为空时仅保留结构化错误码，避免泄露内部敏感诊断细节。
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

// JSONResult 将成功的结构化值编码为 JSON 工具回执，并透传执行错误。
func JSONResult(value any, err error) (ToolResult, error) {
	if err != nil {
		return ToolResult{}, err
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return ToolResult{}, err
	}
	return NewToolSuccess(string(payload)), nil
}

// Environment 是单次工具执行的只读身份与目录边界；OutputDirectory 仅归当前会话私有。
type Environment struct {
	SessionID       string
	AgentID         string
	RunID           string
	ProjectPath     string
	OutputDirectory string
	CallID          string
}

// PathArguments 声明需要按项目根目录做基础规范化的路径参数字段。
// PathArgument 返回本次解码参数对象中的路径字段指针，不得返回共享工具状态。
type PathArguments interface {
	PathArgument() *string
}

// PreparedCall 封装准备阶段冻结的 JSON 输入与强类型执行闭包。
// Input 为规范化并冻结后的 JSON 原文，与 Execute 捕获的参数严格一致，审批与执行不再二次解析。
type PreparedCall struct {
	Input   json.RawMessage
	Execute func(context.Context) (ToolResult, error)
}

// Tool 定义两阶段工具协议：先解码校验并冻结参数（B5），审批放行后再于副作用边界实检执行（B6）。
type Tool interface {
	// Definition 返回只读共享的工具元数据定义，调用方不得原地修改。
	Definition() ToolDefinition
	// NewArguments 返回带业务默认值的独立非 nil 参数结构体指针，供编排层严格解码模型输入。
	NewArguments() any
	// Prepare 接收已解码且路径已基础规范化的参数，完成业务校验并冻结 PreparedCall，不得产生副作用。
	Prepare(args any, env Environment) (PreparedCall, error)
}

// ToolKind 在注册与配置边界区分可配置业务工具与不可配置系统内置工具。
type ToolKind uint8

const (
	BusinessTool ToolKind = iota
	SystemTool
)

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
	Name             string
	Description      string
	InputSchema      json.RawMessage
	Role             core.AgentRole
	IsReadOnly       bool
	SkipApproval     bool
	InitiallyExposed bool
	AllowDelegation  bool

	DefaultArguments func() Arguments
	PrepareArguments func(Arguments, Environment) (Arguments, error)
	Execute          func(context.Context, Arguments, Environment) (ToolResult, error)
}

func (t Function[Arguments]) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: t.InputSchema,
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

func (t Function[Arguments]) Prepare(arguments any, env Environment) (PreparedCall, error) {
	typed, ok := arguments.(*Arguments)
	if !ok || typed == nil {
		return PreparedCall{}, invalidToolCallError(
			"",
			"invalid",
			errors.New("tool arguments type mismatch"),
		)
	}
	args := *typed
	if t.PrepareArguments != nil {
		var err error
		args, err = t.PrepareArguments(args, env)
		if err != nil {
			return PreparedCall{}, err
		}
	}
	frozen, err := json.Marshal(args)
	if err != nil {
		return PreparedCall{}, invalidToolCallError(
			"",
			"invalid",
			fmt.Errorf("marshal frozen tool arguments: %w", err),
		)
	}
	return PreparedCall{
		Input: frozen,
		Execute: func(ctx context.Context) (ToolResult, error) {
			return t.Execute(ctx, args, env)
		},
	}, nil
}

func invalidToolCallError(field, reason string, cause error) error {
	params := map[string]any{}
	if field != "" {
		params[core.ErrParamField] = field
	}
	if reason != "" {
		params[core.ErrParamReason] = reason
	}
	if len(params) == 0 {
		params = nil
	}
	return core.NewError(core.ErrInvalidToolCall, params, cause)
}

func toolNotAvailableError(reason string, cause error) error {
	var params map[string]any
	if reason != "" {
		params = map[string]any{core.ErrParamReason: reason}
	}
	return core.NewError(core.ErrToolNotAvailable, params, cause)
}

func toolExecutionFailedError(reason string, cause error) error {
	var params map[string]any
	if reason != "" {
		params = map[string]any{core.ErrParamReason: reason}
	}
	return core.NewError(core.ErrToolExecutionFailed, params, cause)
}

func toolTimeoutError(cause error) error {
	return core.NewError(core.ErrToolTimeout, nil, cause)
}

// normalizePathInRoot 在 Prepare 阶段执行纯词法根目录防逃逸，避免明显越界路径进入审批或执行流程。
// 若 root 自身经系统符号链接（如 macOS /var -> /private/var）导致绝对路径词法不匹配，再按真实 root 复核一次。
func normalizePathInRoot(root, rawPath string) (string, error) {
	normalized, err := platform.NormalizePathInRoot(root, rawPath)
	if err == nil || !errors.Is(err, platform.ErrPathOutsideRoot) {
		return normalized, err
	}
	unified := filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/"))
	if !filepath.IsAbs(unified) {
		return "", err
	}
	realRoot, evalErr := filepath.EvalSymlinks(root)
	if evalErr != nil {
		return "", err
	}
	realRoot = filepath.Clean(realRoot)
	if platform.PathKey(realRoot) == platform.PathKey(root) {
		return "", err
	}
	return platform.NormalizePathInRoot(realRoot, rawPath)
}

// classifyPathError 将平台路径边界哨兵错误映射为组 D 结构化工具错误。
func classifyPathError(field string, err error) error {
	switch {
	case errors.Is(err, platform.ErrPathOutsideRoot):
		return invalidToolCallError(field, "path_outside_root", err)
	case errors.Is(err, platform.ErrSymlinkNotAllowed):
		return invalidToolCallError(field, "symlink_escape", err)
	case errors.Is(err, platform.ErrNotDirectory):
		return invalidToolCallError(field, "not_directory", err)
	case errors.Is(err, platform.ErrNotRegularFile), errors.Is(err, platform.ErrInvalidPath):
		return invalidToolCallError(field, "invalid", err)
	default:
		return toolExecutionFailedError("", err)
	}
}
