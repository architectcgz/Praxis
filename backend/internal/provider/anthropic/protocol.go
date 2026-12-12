package anthropicmessages

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"praxis/internal/provider/httpclient"
)

// Anthropic Messages 线缆协议常量。
const (
	messagesEndpointPath = "/v1/messages"
	anthropicVersion     = "2023-06-01"

	roleUser      = "user"
	roleAssistant = "assistant"

	objectTypeMessage     = "message"
	cacheControlEphemeral = "ephemeral"
	thinkingModeEnabled   = "enabled"
	thinkingModeDisabled  = "disabled"
	minThinkingBudget     = 1024
	formatTypeJSONSchema  = "json_schema"
	reasoningLevelOff     = "off"

	blockTypeText             = "text"
	blockTypeToolUse          = "tool_use"
	blockTypeToolResult       = "tool_result"
	blockTypeToolReference    = "tool_reference"
	blockTypeThinking         = "thinking"
	blockTypeRedactedThinking = "redacted_thinking"

	deltaTypeText      = "text_delta"
	deltaTypeThinking  = "thinking_delta"
	deltaTypeSignature = "signature_delta"
	deltaTypeInputJSON = "input_json_delta"
	deltaTypeCitations = "citations_delta"

	eventMessageStart      = "message_start"
	eventContentBlockStart = "content_block_start"
	eventContentBlockDelta = "content_block_delta"
	eventContentBlockStop  = "content_block_stop"
	eventMessageDelta      = "message_delta"
	eventMessageStop       = "message_stop"
	eventPing              = "ping"
	eventError             = "error"

	stopReasonEndTurn                    = "end_turn"
	stopReasonToolUse                    = "tool_use"
	stopReasonMaxTokens                  = "max_tokens"
	stopReasonModelContextWindowExceeded = "model_context_window_exceeded"
	stopReasonPauseTurn                  = "pause_turn"
	stopReasonRefusal                    = "refusal"
	stopReasonStopSequence               = "stop_sequence"
)

// 请求 DTO 独立于响应 Content Block；重放签名载荷时保留原始 JSON。
type anthropicRequest struct {
	Model        string                    `json:"model"`
	Messages     []anthropicMessage        `json:"messages"`
	System       string                    `json:"system,omitempty"`
	Stream       bool                      `json:"stream"`
	MaxTokens    int                       `json:"max_tokens"`
	CacheControl anthropicCacheControl     `json:"cache_control"`
	Thinking     *anthropicThinking        `json:"thinking,omitempty"`
	OutputConfig *anthropicOutputConfig    `json:"output_config,omitempty"`
	Tools        []anthropicToolDefinition `json:"tools,omitempty"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitzero"`
}

type anthropicOutputConfig struct {
	Effort string               `json:"effort,omitempty"`
	Format *anthropicJSONSchema `json:"format,omitempty"`
}

type anthropicJSONSchema struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type anthropicToolDefinition struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	DeferLoading bool            `json:"defer_loading,omitzero"`
}

type anthropicMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type requestTextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type requestToolUseBlock struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type requestToolResultBlock struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	Content   any    `json:"content"`
	IsError   bool   `json:"is_error,omitzero"`
}

type requestToolReferenceBlock struct {
	Type     string `json:"type"`
	ToolName string `json:"tool_name"`
}

func classifyAnthropicError(errType, message string) error {
	retryable := isRetryableAnthropicError(errType)
	return httpclient.ProviderError(
		nil,
		retryable,
		fmt.Errorf("anthropic upstream error (%s): %s", errType, message),
	)
}

func isRetryableAnthropicError(errType string) bool {
	switch strings.ToLower(errType) {
	case "overloaded_error", "rate_limit_error", "api_error", "timeout_error":
		return true
	default:
		return false
	}
}

func parseJSONObject(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("anthropic schema requires an object")
	}
	return fields, nil
}

func validateRequiredFields(fields map[string]json.RawMessage, required ...string) error {
	for _, name := range required {
		if raw := fields[name]; len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("anthropic missing or null field %q", name)
		}
	}
	return nil
}

// decodeObject 保留未知附加字段的扩展空间，但不补齐缺失或 null 的必填字段。
func decodeObject(data []byte, target any, required ...string) error {
	fields, err := parseJSONObject(data)
	if err != nil {
		return err
	}
	if err := validateRequiredFields(fields, required...); err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}
