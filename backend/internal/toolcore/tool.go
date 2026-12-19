// Package toolcore 提供与具体工具和上游模型协议解耦的工具接口、注册表、路径安全护栏与大输出转存。
package toolcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"praxis/core"
)

const maxRawPreviewBytes = 512

// Environment 传递单次工具准备与执行所需的房间、智能体与安全目录边界。
type Environment struct {
	RoomID           string
	RoomKind         core.RoomKind
	AgentID          string
	WorkDir          string
	DataRoot         string
	AllowedSkillDirs []string
	Spill            *OutputSpill
}

// ToolResult 表示单个工具执行完成后的结构化回执。
type ToolResult struct {
	Text        string
	SpilledPath string
	Data        any
}

// PreparedCall 封装准备阶段冻结后的摘要、参数预览与零二次解析的执行闭包。
type PreparedCall struct {
	Summary    string
	RawPreview string
	Execute    func(context.Context) (ToolResult, error)
}

// Tool 定义两阶段工具协议：先在 Prepare 校验参数与安全边界，审批通过后再执行副作用。
type Tool interface {
	Definition() core.ToolDefinition
	NewArguments() any
	Prepare(ctx context.Context, env Environment, args any) (PreparedCall, error)
}

// ApprovalPolicy 声明工具是否需要经过审批门控；未实现时默认保守视为需要审批。
type ApprovalPolicy interface {
	RequiresApproval() bool
}

// ReadOnlyPolicy 声明工具是否只读无副作用；未实现时默认保守视为有副作用。
type ReadOnlyPolicy interface {
	IsReadOnly() bool
}

// RequiresApproval 判断工具是否受审批策略门控，未声明策略时默认返回 true。
func RequiresApproval(tool Tool) bool {
	if policy, ok := tool.(ApprovalPolicy); ok {
		return policy.RequiresApproval()
	}
	return true
}

// IsReadOnly 判断工具是否声明为只读无副作用，未声明策略时默认返回 false。
func IsReadOnly(tool Tool) bool {
	if policy, ok := tool.(ReadOnlyPolicy); ok {
		return policy.IsReadOnly()
	}
	return false
}

// Function 提供强类型工具声明与两阶段准备适配，零值默认有副作用且需要审批。
type Function[Args any] struct {
	Name         string
	Description  string
	InputSchema  json.RawMessage
	ReadOnly     bool
	SkipApproval bool
	DefaultArgs  func() Args
	DescribeCall func(Args, Environment) (summary, rawPreview string)
	ValidateArgs func(context.Context, Environment, Args) (Args, error)
	Execute      func(context.Context, Environment, Args) (ToolResult, error)
}

// Definition 返回只读模型可见工具定义。
func (f Function[Args]) Definition() core.ToolDefinition {
	return core.ToolDefinition{
		Name:        f.Name,
		Description: f.Description,
		InputSchema: f.InputSchema,
		ReadOnly:    f.ReadOnly,
	}
}

// IsReadOnly 实现 ReadOnlyPolicy。
func (f Function[Args]) IsReadOnly() bool {
	return f.ReadOnly
}

// RequiresApproval 实现 ApprovalPolicy。
func (f Function[Args]) RequiresApproval() bool {
	return !f.SkipApproval
}

// NewArguments 返回独立参数结构体指针供边界解码器填充。
func (f Function[Args]) NewArguments() any {
	if f.DefaultArgs != nil {
		return new(f.DefaultArgs())
	}
	return new(Args)
}

// Prepare 校验已解码参数、生成审批摘要并冻结执行闭包。
func (f Function[Args]) Prepare(
	ctx context.Context,
	env Environment,
	rawArgs any,
) (PreparedCall, error) {
	typed, ok := rawArgs.(*Args)
	if !ok || typed == nil {
		return PreparedCall{}, core.NewError(
			core.ErrInvalidInput,
			"工具参数格式无效。",
			errors.New("tool arguments type mismatch"),
		)
	}
	args := *typed
	if f.ValidateArgs != nil {
		var err error
		args, err = f.ValidateArgs(ctx, env, args)
		if err != nil {
			return PreparedCall{}, err
		}
	}

	var summary, preview string
	if f.DescribeCall != nil {
		summary, preview = f.DescribeCall(args, env)
	} else {
		summary = f.Name
		preview = marshalPreview(args)
	}
	return PreparedCall{
		Summary:    summary,
		RawPreview: preview,
		Execute: func(execCtx context.Context) (ToolResult, error) {
			return f.Execute(execCtx, env, args)
		},
	}, nil
}

// DecodeArguments 在模型调用不可信边界严格解码 JSON 对象参数到 dst，拒绝尾随脏数据与非对象载荷。
func DecodeArguments(raw json.RawMessage, dst any) error {
	if !utf8.Valid(raw) {
		return core.NewError(
			core.ErrInvalidInput,
			"工具参数包含无效 UTF-8 字符。",
			errors.New("tool arguments must be valid UTF-8"),
		)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if trimmed[0] != '{' {
		return core.NewError(
			core.ErrInvalidInput,
			"工具参数必须是 JSON 对象。",
			errors.New("tool arguments must be a JSON object"),
		)
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(dst); err != nil {
		return core.NewError(
			core.ErrInvalidInput,
			"工具参数解析失败，请检查字段类型与格式。",
			fmt.Errorf("decode tool arguments: %w", err),
		)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return core.NewError(
			core.ErrInvalidInput,
			"工具参数包含多余的尾随内容。",
			errors.New("trailing data after tool arguments JSON object"),
		)
	}
	return nil
}

func marshalPreview(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	text := string(bytes.TrimSpace(buf.Bytes()))
	return truncateUTF8(text, maxRawPreviewBytes)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}
