package openaichat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"praxis/internal/provider/httpclient"
)

// OpenAI Chat Completions 线缆协议常量。
const (
	chatEndpointPath = "/v1/chat/completions"

	roleSystem    = "system"
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"

	objectChatCompletion      = "chat.completion"
	objectChatCompletionChunk = "chat.completion.chunk"

	toolTypeFunction         = "function"
	responseFormatJSONSchema = "json_schema"
	reasoningLevelOff        = "off"

	finishReasonStop          = "stop"
	finishReasonToolCalls     = "tool_calls"
	finishReasonLength        = "length"
	finishReasonContentFilter = "content_filter"

	sseEventMessage = "message"
	sseDoneMarker   = "[DONE]"
)

// 协议 DTO 仅描述官方 Chat Completions 文本与 Function Calling 字段。
type chatRequest struct {
	Model               string              `json:"model"`
	Messages            []chatMessage       `json:"messages"`
	N                   int                 `json:"n"`
	Stream              bool                `json:"stream"`
	StreamOptions       *chatStreamOptions  `json:"stream_options,omitempty"`
	ReasoningEffort     string              `json:"reasoning_effort,omitempty"`
	MaxCompletionTokens int                 `json:"max_completion_tokens"`
	Tools               []chatTool          `json:"tools,omitempty"`
	PromptCacheKey      string              `json:"prompt_cache_key,omitempty"`
	ResponseFormat      *chatResponseFormat `json:"response_format,omitempty"`
}

type chatResponseFormat struct {
	Type       string         `json:"type"`
	JSONSchema chatJSONSchema `json:"json_schema"`
}

type chatJSONSchema struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict"`
}

type chatStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatTool struct {
	Type     string                 `json:"type"`
	Function chatFunctionDefinition `json:"function"`
}

type chatFunctionDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type chatToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatFunctionCall `json:"function"`
}

type chatFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatCompletionResponse struct {
	ID      string                         `json:"id"`
	Object  string                         `json:"object"`
	Created *int64                         `json:"created"`
	Model   string                         `json:"model"`
	Choices []chatCompletionResponseChoice `json:"choices"`
	Usage   *json.RawMessage               `json:"usage"`
}

type chatCompletionResponseChoice struct {
	Index        *int                           `json:"index"`
	Message      *chatCompletionResponseMessage `json:"message"`
	FinishReason *string                        `json:"finish_reason"`
}

type chatCompletionResponseMessage struct {
	Role      string                       `json:"role"`
	Content   *string                      `json:"content"`
	Refusal   *string                      `json:"refusal"`
	ToolCalls []chatCompletionResponseCall `json:"tool_calls"`
}

type chatCompletionResponseCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatFunctionCall `json:"function"`
}

func (m *chatCompletionResponseMessage) UnmarshalJSON(data []byte) error {
	fields, err := parseJSONObject(data)
	if err != nil {
		return err
	}
	for _, name := range []string{"function_call", "audio"} {
		if raw := fields[name]; len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("openai chat unsupported message field %q", name)
		}
	}
	if err := rejectNullFields(fields, "tool_calls"); err != nil {
		return err
	}
	if err := validateRequiredFields(fields, "role"); err != nil {
		return err
	}
	type wire chatCompletionResponseMessage
	return json.Unmarshal(data, (*wire)(m))
}

func (c *chatCompletionResponseCall) UnmarshalJSON(data []byte) error {
	type wire chatCompletionResponseCall
	if err := decodeObject(data, (*wire)(c), "id", "type", "function"); err != nil {
		return err
	}
	if c.ID == "" || c.Type != toolTypeFunction || c.Function.Name == "" {
		return errors.New("openai chat invalid response tool call")
	}
	return nil
}

func decodeChatErrorEnvelope(fields map[string]json.RawMessage) (bool, error) {
	raw := fields["error"]
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, nil
	}
	var detail chatError
	if err := decodeObject(raw, &detail, "type", "message"); err != nil {
		return true, httpclient.ContractError(err)
	}
	return true, classifyChatError(detail)
}

func classifyChatError(detail chatError) error {
	retryable := isRetryableChatError(detail.Type, detail.Code)
	return httpclient.ProviderError(
		nil,
		retryable,
		fmt.Errorf("openai chat upstream error (%s): %s", detail.Type, detail.Message),
	)
}

func isRetryableChatError(errType string, code *string) bool {
	kind := strings.ToLower(errType)
	if kind == "server_error" || kind == "rate_limit_error" || kind == "overloaded_error" || kind == "api_error" {
		return true
	}
	if code == nil {
		return false
	}
	switch strings.ToLower(*code) {
	case "rate_limit_exceeded", "server_error", "service_unavailable", "timeout", "too_many_requests":
		return true
	default:
		return false
	}
}

func rejectNullFields(fields map[string]json.RawMessage, names ...string) error {
	for _, name := range names {
		if raw, exists := fields[name]; exists && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("openai chat null field %q", name)
		}
	}
	return nil
}

func parseJSONObject(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("openai chat schema requires an object")
	}
	return fields, nil
}

func validateRequiredFields(fields map[string]json.RawMessage, required ...string) error {
	for _, name := range required {
		if raw := fields[name]; len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("openai chat missing or null field %q", name)
		}
	}
	return nil
}

// decodeObject 校验必填且不可空字段，附加字段不影响已支持的协议语义。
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
