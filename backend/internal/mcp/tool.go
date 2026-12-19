package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"praxis/core"
	"praxis/internal/tools"
)

const (
	maxModelToolNameLen = 64
	emptyObjectSchema   = `{"type":"object","properties":{}}`
)

var errToolCallTimeout = errors.New("mcp tool call timed out")

// remoteTool 将单个标准 MCP 工具适配为 Praxis 两阶段 tools.Tool 协议实现。
// 默认延迟加载、串行执行、需人工审批且不可委派；仅当配置显式启用 TrustReadOnly 且工具声明 readOnlyHint 时放宽。
type remoteTool struct {
	definition tools.ToolDefinition
	rawName    string
	serverName string
	timeout    time.Duration
	readOnly   bool
	session    *sdkmcp.ClientSession
}

func newRemoteTool(
	policy remoteToolPolicy,
	session *sdkmcp.ClientSession,
	spec *sdkmcp.Tool,
) *remoteTool {
	readOnly := policy.trustReadOnly && spec.Annotations != nil && spec.Annotations.ReadOnlyHint
	rawSchema, schemaObj := normalizeInputSchema(spec.InputSchema)
	return &remoteTool{
		definition: tools.ToolDefinition{
			Name:              formatModelToolName(policy.serverName, spec.Name),
			Description:       formatToolDescription(policy.serverName, spec),
			InputSchema:       rawSchema,
			InputSchemaObject: schemaObj,
		},
		rawName:    spec.Name,
		serverName: policy.serverName,
		timeout:    policy.timeout,
		readOnly:   readOnly,
		session:    session,
	}
}

func (t *remoteTool) Definition() tools.ToolDefinition { return t.definition }

func (t *remoteTool) ExposeInitially() bool { return false }

func (t *remoteTool) ReadOnly() bool { return t.readOnly }

func (t *remoteTool) RequiresApproval() bool { return !t.readOnly }

func (t *remoteTool) Delegatable() bool { return t.readOnly }

func (t *remoteTool) NewArguments() any { return new(json.RawMessage) }

func (t *remoteTool) Prepare(arguments any, _ tools.Environment) (tools.PreparedCall, *tools.CallError) {
	rawPtr, ok := arguments.(*json.RawMessage)
	if !ok || rawPtr == nil {
		return tools.PreparedCall{}, &tools.CallError{
			Failure: core.Failure{Code: string(core.ErrInvalidToolCall)},
			Message: "The tool call arguments are invalid.",
			Cause:   errors.New("mcp tool arguments type mismatch"),
		}
	}

	var compact bytes.Buffer
	raw := bytes.TrimSpace(*rawPtr)
	if len(raw) == 0 {
		compact.WriteString("{}")
	} else if err := json.Compact(&compact, raw); err != nil {
		return tools.PreparedCall{}, &tools.CallError{
			Failure: core.Failure{Code: string(core.ErrInvalidToolCall)},
			Message: "The tool call arguments must be a valid JSON object.",
			Cause:   fmt.Errorf("compact mcp tool arguments: %w", err),
		}
	}

	frozen := json.RawMessage(bytes.Clone(compact.Bytes()))
	return tools.PreparedCall{
		Input: frozen,
		Execute: func(ctx context.Context) tools.ToolResult {
			return t.execute(ctx, frozen)
		},
	}, nil
}

func (t *remoteTool) execute(ctx context.Context, args json.RawMessage) tools.ToolResult {
	if err := ctx.Err(); err != nil {
		return tools.NewToolInterrupted(core.ToolInterruptCanceled, "Tool execution was canceled.", err)
	}

	callCtx, cancel := context.WithTimeoutCause(ctx, t.timeout, errToolCallTimeout)
	defer cancel()

	result, err := t.session.CallTool(callCtx, &sdkmcp.CallToolParams{
		Name:      t.rawName,
		Arguments: args,
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tools.NewToolInterrupted(core.ToolInterruptCanceled, "Tool execution was canceled.", ctxErr)
		}
		if errors.Is(context.Cause(callCtx), errToolCallTimeout) || callCtx.Err() != nil {
			res := tools.NewToolFailure(
				core.Failure{Code: string(core.ErrToolTimeout)},
				fmt.Sprintf("MCP tool %q on server %q timed out after %s.", t.rawName, t.serverName, t.timeout),
			)
			res.Cause = fmt.Errorf("mcp tool %q on server %q timed out: %w", t.rawName, t.serverName, err)
			return res
		}
		res := tools.NewToolFailure(
			core.Failure{Code: string(core.ErrToolExecutionFailed)},
			fmt.Sprintf("MCP tool %q on server %q failed to execute.", t.rawName, t.serverName),
		)
		res.Cause = fmt.Errorf("call mcp tool %q on server %q: %w", t.rawName, t.serverName, err)
		return res
	}
	if result == nil {
		return tools.NewToolSuccess("")
	}

	text := formatCallResult(result)
	if result.IsError {
		msg := strings.TrimSpace(text)
		if msg == "" {
			msg = fmt.Sprintf("MCP tool %q on server %q returned an error.", t.rawName, t.serverName)
		}
		res := tools.NewToolFailure(core.Failure{Code: string(core.ErrToolExecutionFailed)}, msg)
		res.Cause = fmt.Errorf("mcp tool %q on server %q reported error", t.rawName, t.serverName)
		return res
	}
	return tools.NewToolSuccess(text)
}

// formatModelToolName 构造符合模型厂商字符集（^[a-zA-Z0-9_-]{1,64}$）且稳定无碰撞的 MCP 工具名。
func formatModelToolName(serverName, toolName string) string {
	cleanServer, serverChanged := sanitizeNameSegment(serverName, "server")
	cleanTool, toolChanged := sanitizeNameSegment(toolName, "tool")
	base := "mcp__" + cleanServer + "__" + cleanTool
	if !serverChanged && !toolChanged && len(base) <= maxModelToolNameLen {
		return base
	}

	sum := sha256.Sum256([]byte(serverName + "\x00" + toolName))
	suffix := "_" + hex.EncodeToString(sum[:4])
	maxBaseLen := maxModelToolNameLen - len(suffix)
	if len(base) > maxBaseLen {
		base = strings.TrimRight(base[:maxBaseLen], "_")
	}
	return base + suffix
}

func sanitizeNameSegment(raw, fallback string) (string, bool) {
	if raw == "" {
		return fallback, true
	}
	var (
		b       strings.Builder
		changed bool
	)
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
			changed = true
		}
	}
	out := b.String()
	if strings.Trim(out, "_") == "" {
		return fallback, true
	}
	return out, changed
}

func formatToolDescription(serverName string, spec *sdkmcp.Tool) string {
	desc := strings.TrimSpace(spec.Description)
	if desc == "" {
		desc = strings.TrimSpace(spec.Title)
	}
	if desc == "" && spec.Annotations != nil {
		desc = strings.TrimSpace(spec.Annotations.Title)
	}
	prefix := fmt.Sprintf("[MCP:%s]", serverName)
	if desc == "" {
		return fmt.Sprintf("%s Tool %q", prefix, spec.Name)
	}
	return prefix + " " + desc
}

func emptySchemaPair() (json.RawMessage, map[string]any) {
	return json.RawMessage(emptyObjectSchema), map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

// normalizeInputSchema 确保发往各模型 Provider 的 JSON Schema 为合法对象且包含 type/properties 基础字段，
// 同时返回原始字节与预解码对象，消除模型请求编码热路径重复反序列化。
func normalizeInputSchema(raw any) (json.RawMessage, map[string]any) {
	if raw == nil {
		return emptySchemaPair()
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return emptySchemaPair()
	}
	var schema map[string]any
	if err := json.Unmarshal(encoded, &schema); err != nil || schema == nil {
		return emptySchemaPair()
	}
	delete(schema, "$schema")
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if typ, ok := schema["type"].(string); ok && typ == "object" {
		if _, hasProps := schema["properties"]; !hasProps {
			schema["properties"] = map[string]any{}
		}
	}
	normalized, err := json.Marshal(schema)
	if err != nil {
		return emptySchemaPair()
	}
	return json.RawMessage(normalized), schema
}

func formatCallResult(result *sdkmcp.CallToolResult) string {
	parts := make([]string, 0, len(result.Content))
	for _, item := range result.Content {
		if formatted := formatContentItem(item); formatted != "" {
			parts = append(parts, formatted)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n\n")
	}
	if result.StructuredContent != nil {
		if encoded, err := json.Marshal(result.StructuredContent); err == nil {
			return string(encoded)
		}
	}
	return ""
}

func formatContentItem(item sdkmcp.Content) string {
	switch content := item.(type) {
	case *sdkmcp.TextContent:
		if content == nil {
			return ""
		}
		return content.Text
	case *sdkmcp.ImageContent:
		if content == nil {
			return ""
		}
		return fmt.Sprintf("[image content omitted: mimeType=%s, bytes=%d]", content.MIMEType, len(content.Data))
	case *sdkmcp.AudioContent:
		if content == nil {
			return ""
		}
		return fmt.Sprintf("[audio content omitted: mimeType=%s, bytes=%d]", content.MIMEType, len(content.Data))
	case *sdkmcp.EmbeddedResource:
		if content == nil || content.Resource == nil {
			return ""
		}
		res := content.Resource
		if res.Text != "" {
			if res.URI != "" {
				return fmt.Sprintf("[resource %s]\n%s", res.URI, res.Text)
			}
			return res.Text
		}
		return fmt.Sprintf(
			"[embedded binary resource omitted: uri=%s, mimeType=%s, bytes=%d]",
			res.URI,
			res.MIMEType,
			len(res.Blob),
		)
	case *sdkmcp.ResourceLink:
		if content == nil {
			return ""
		}
		var b strings.Builder
		fmt.Fprintf(&b, "[resource link: %s", content.URI)
		if content.Name != "" {
			fmt.Fprintf(&b, ", name=%s", content.Name)
		}
		if content.MIMEType != "" {
			fmt.Fprintf(&b, ", mimeType=%s", content.MIMEType)
		}
		b.WriteByte(']')
		if content.Description != "" {
			b.WriteByte('\n')
			b.WriteString(content.Description)
		}
		return b.String()
	default:
		if item == nil {
			return ""
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}
