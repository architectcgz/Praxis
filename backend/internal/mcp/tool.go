package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/toolcore"
)

const (
	maxModelToolNameLen = 64
	maxPreviewBytes     = 512
	emptyObjectSchema   = `{"type":"object","properties":{}}`
)

var errToolCallTimeout = errors.New("mcp tool call timed out")

type remoteToolPolicy struct {
	serverName    string
	timeout       time.Duration
	trustReadOnly bool
	allowTools    []string
	denyTools     []string
}

func newRemoteToolPolicy(cfg config.MCPServerConfig) remoteToolPolicy {
	return remoteToolPolicy{
		serverName:    cfg.Name,
		timeout:       cfg.Timeout,
		trustReadOnly: cfg.TrustReadOnly,
		allowTools:    slices.Clone(cfg.AllowTools),
		denyTools:     slices.Clone(cfg.DenyTools),
	}
}

func (p remoteToolPolicy) allowsTool(rawName, modelName string) bool {
	if len(p.allowTools) > 0 && !matchesGlobList(rawName, modelName, p.allowTools) {
		return false
	}
	if len(p.denyTools) > 0 && matchesGlobList(rawName, modelName, p.denyTools) {
		return false
	}
	return true
}

func matchesGlobList(rawName, modelName string, patterns []string) bool {
	for _, rawPattern := range patterns {
		pattern := strings.TrimSpace(rawPattern)
		if pattern == "" {
			continue
		}
		if pattern == "*" || pattern == rawName || pattern == modelName {
			return true
		}
		if matched, err := path.Match(pattern, rawName); err == nil && matched {
			return true
		}
		if matched, err := path.Match(pattern, modelName); err == nil && matched {
			return true
		}
	}
	return false
}

// remoteTool 将单个标准 MCP 工具直接适配为 toolcore.Tool（无延迟加载），
// 默认保守视为有副作用并需审批，仅当显式开启 TrustReadOnly 且远端声明 readOnlyHint 时标记只读免审批。
type remoteTool struct {
	definition core.ToolDefinition
	rawName    string
	serverName string
	timeout    time.Duration
	readOnly   bool
	session    *sdkmcp.ClientSession
}

var (
	_ toolcore.Tool           = (*remoteTool)(nil)
	_ toolcore.ReadOnlyPolicy = (*remoteTool)(nil)
	_ toolcore.ApprovalPolicy = (*remoteTool)(nil)
)

func newRemoteTool(
	policy remoteToolPolicy,
	session *sdkmcp.ClientSession,
	spec *sdkmcp.Tool,
	modelName string,
) *remoteTool {
	readOnly := policy.trustReadOnly && spec.Annotations != nil && spec.Annotations.ReadOnlyHint
	return &remoteTool{
		definition: core.ToolDefinition{
			Name:        modelName,
			Description: formatToolDescription(policy.serverName, spec),
			InputSchema: normalizeInputSchema(spec.InputSchema),
			ReadOnly:    readOnly,
		},
		rawName:    spec.Name,
		serverName: policy.serverName,
		timeout:    policy.timeout,
		readOnly:   readOnly,
		session:    session,
	}
}

func (t *remoteTool) Definition() core.ToolDefinition { return t.definition }

func (t *remoteTool) IsReadOnly() bool { return t.readOnly }

func (t *remoteTool) RequiresApproval() bool { return !t.readOnly }

func (t *remoteTool) NewArguments() any { return new(map[string]any) }

// Prepare 严格校验远端 MCP 调用参数为 JSON 对象（空参数视为 {}，拒绝数组、null 与标量）。
func (t *remoteTool) Prepare(
	_ context.Context,
	_ toolcore.Environment,
	rawArgs any,
) (toolcore.PreparedCall, error) {
	frozen, preview, err := normalizeCallObject(rawArgs)
	if err != nil {
		return toolcore.PreparedCall{}, err
	}
	return toolcore.PreparedCall{
		Summary:    fmt.Sprintf("MCP %s/%s", t.serverName, t.rawName),
		RawPreview: preview,
		Execute: func(ctx context.Context) (toolcore.ToolResult, error) {
			return t.execute(ctx, frozen)
		},
	}, nil
}

func normalizeCallObject(rawArgs any) (map[string]any, string, error) {
	var obj map[string]any
	switch v := rawArgs.(type) {
	case *map[string]any:
		if v == nil {
			obj = map[string]any{}
		} else if *v == nil {
			return nil, "", core.NewError(
				core.ErrInvalidInput,
				"MCP 工具参数必须是 JSON 对象。",
				errors.New("mcp tool arguments cannot be null"),
			)
		} else {
			obj = *v
		}
	case map[string]any:
		if v == nil {
			obj = map[string]any{}
		} else {
			obj = v
		}
	case *json.RawMessage:
		if v == nil || len(bytes.TrimSpace(*v)) == 0 {
			obj = map[string]any{}
		} else {
			if err := toolcore.DecodeArguments(*v, &obj); err != nil {
				return nil, "", err
			}
			if obj == nil {
				return nil, "", core.NewError(
					core.ErrInvalidInput,
					"MCP 工具参数必须是 JSON 对象。",
					errors.New("mcp tool arguments must be a JSON object"),
				)
			}
		}
	default:
		return nil, "", core.NewError(
			core.ErrInvalidInput,
			"MCP 工具参数类型无效。",
			errors.New("mcp tool arguments type mismatch"),
		)
	}

	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, "", core.NewError(
			core.ErrInvalidInput,
			"MCP 工具参数无法序列化为合法 JSON 对象。",
			fmt.Errorf("marshal mcp tool arguments: %w", err),
		)
	}
	preview := truncateUTF8(string(encoded), maxPreviewBytes)
	return obj, preview, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := max(maxBytes-3, 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func (t *remoteTool) execute(ctx context.Context, args map[string]any) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}

	callCtx, cancel := context.WithTimeoutCause(ctx, t.timeout, errToolCallTimeout)
	defer cancel()

	result, err := t.session.CallTool(callCtx, &sdkmcp.CallToolParams{
		Name:      t.rawName,
		Arguments: args,
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
		}
		if errors.Is(context.Cause(callCtx), errToolCallTimeout) || callCtx.Err() != nil {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrTimeout,
				fmt.Sprintf("MCP 工具 %s/%s 执行超时（%s）。", t.serverName, t.rawName, t.timeout),
				fmt.Errorf("mcp tool %q on server %q timed out: %w", t.rawName, t.serverName, err),
			)
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrUpstream,
			fmt.Sprintf("MCP 工具 %s/%s 调用失败。", t.serverName, t.rawName),
			fmt.Errorf("call mcp tool %q on server %q: %w", t.rawName, t.serverName, err),
		)
	}
	if result == nil {
		return toolcore.ToolResult{}, nil
	}

	text := formatCallResult(result)
	if result.IsError {
		msg := strings.TrimSpace(text)
		if msg == "" {
			msg = fmt.Sprintf("MCP tool %q on server %q returned an error.", t.rawName, t.serverName)
		}
		return toolcore.ToolResult{Text: msg}, core.NewError(
			core.ErrUpstream,
			fmt.Sprintf("MCP 工具 %s/%s 返回错误。", t.serverName, t.rawName),
			fmt.Errorf("mcp tool %q on server %q reported error: %s", t.rawName, t.serverName, msg),
		)
	}
	return toolcore.ToolResult{Text: text}, nil
}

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

func normalizeInputSchema(raw any) json.RawMessage {
	if raw == nil {
		return json.RawMessage(emptyObjectSchema)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return json.RawMessage(emptyObjectSchema)
	}
	var schema map[string]any
	if err := json.Unmarshal(encoded, &schema); err != nil || schema == nil {
		return json.RawMessage(emptyObjectSchema)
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
		return json.RawMessage(emptyObjectSchema)
	}
	return json.RawMessage(normalized)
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
