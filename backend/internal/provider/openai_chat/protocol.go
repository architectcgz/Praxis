package openaichat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
)

// OpenAI Chat Completions 线缆协议常量。
const (
	protocolName     = "openai chat"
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
	Created int64                          `json:"created"`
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
	fields, err := provider.ParseJSONObject(protocolName, data)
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
	if err := provider.ValidateRequiredFields(protocolName, fields, "role"); err != nil {
		return err
	}
	type wire chatCompletionResponseMessage
	return json.Unmarshal(data, (*wire)(m))
}

func (c *chatCompletionResponseCall) UnmarshalJSON(data []byte) error {
	type wire chatCompletionResponseCall
	if err := provider.DecodeObject(protocolName, data, (*wire)(c), "id", "type", "function"); err != nil {
		return err
	}
	if c.ID == "" || c.Type != toolTypeFunction || c.Function.Name == "" {
		return errors.New("openai chat invalid response tool call")
	}
	return nil
}

func decodeChatErrorEnvelope(fields map[string]json.RawMessage) (*chatError, error) {
	raw := fields["error"]
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var detail chatError
	if err := provider.DecodeObject(protocolName, raw, &detail, "type", "message"); err != nil {
		return nil, err
	}
	return &detail, nil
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
	switch strings.ToLower(errType) {
	case "server_error", "rate_limit_error", "overloaded_error", "api_error", "timeout_error",
		"service_unavailable", "internal_error", "overloaded":
		return true
	}
	if code == nil {
		return false
	}
	switch strings.ToLower(*code) {
	case "server_error", "rate_limit_exceeded", "too_many_requests", "service_unavailable",
		"timeout", "overloaded", "internal_error":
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
