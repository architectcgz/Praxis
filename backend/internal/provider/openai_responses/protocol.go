package openairesponses

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"praxis/internal/provider/httpclient"
)

// OpenAI Responses 线缆协议常量。
const (
	responsesEndpointPath = "/v1/responses"

	roleSystem    = "system"
	roleUser      = "user"
	roleAssistant = "assistant"

	objectResponse            = "response"
	includeEncryptedReasoning = "reasoning.encrypted_content"
	formatTypeJSONSchema      = "json_schema"
	reasoningSummaryAuto      = "auto"
	reasoningLevelOff         = "off"

	toolTypeFunction   = "function"
	toolTypeToolSearch = "tool_search"
	executionClient    = "client"

	itemTypeMessage            = "message"
	itemTypeReasoning          = "reasoning"
	itemTypeFunctionCall       = "function_call"
	itemTypeFunctionCallOutput = "function_call_output"
	itemTypeToolSearchCall     = "tool_search_call"
	itemTypeToolSearchOutput   = "tool_search_output"

	partTypeInputText     = "input_text"
	partTypeOutputText    = "output_text"
	partTypeRefusal       = "refusal"
	partTypeSummaryText   = "summary_text"
	partTypeReasoningText = "reasoning_text"

	statusQueued     = "queued"
	statusInProgress = "in_progress"
	statusCompleted  = "completed"
	statusFailed     = "failed"
	statusIncomplete = "incomplete"
	statusCancelled  = "cancelled"

	incompleteReasonMaxOutputTokens = "max_output_tokens"
	incompleteReasonContentFilter   = "content_filter"

	eventResponseCreated            = "response.created"
	eventResponseInProgress         = "response.in_progress"
	eventResponseCompleted          = "response.completed"
	eventResponseFailed             = "response.failed"
	eventResponseIncomplete         = "response.incomplete"
	eventResponseQueued             = "response.queued"
	eventOutputItemAdded            = "response.output_item.added"
	eventOutputItemDone             = "response.output_item.done"
	eventContentPartAdded           = "response.content_part.added"
	eventContentPartDone            = "response.content_part.done"
	eventOutputTextDelta            = "response.output_text.delta"
	eventOutputTextDone             = "response.output_text.done"
	eventOutputTextAnnotationAdded  = "response.output_text.annotation.added"
	eventRefusalDelta               = "response.refusal.delta"
	eventRefusalDone                = "response.refusal.done"
	eventReasoningSummaryPartAdded  = "response.reasoning_summary_part.added"
	eventReasoningSummaryPartDone   = "response.reasoning_summary_part.done"
	eventReasoningSummaryTextDelta  = "response.reasoning_summary_text.delta"
	eventReasoningSummaryTextDone   = "response.reasoning_summary_text.done"
	eventReasoningTextDelta         = "response.reasoning_text.delta"
	eventReasoningTextDone          = "response.reasoning_text.done"
	eventFunctionCallArgumentsDelta = "response.function_call_arguments.delta"
	eventFunctionCallArgumentsDone  = "response.function_call_arguments.done"
	eventStreamError                = "error"
)

// 请求 DTO 与输出 DTO 分离，历史文本使用官方 EasyInputMessage。
type requestPayload struct {
	Model           string              `json:"model"`
	Input           []json.RawMessage   `json:"input"`
	Stream          bool                `json:"stream"`
	Store           bool                `json:"store"`
	Include         []string            `json:"include"`
	Reasoning       *reasoningConfig    `json:"reasoning,omitempty"`
	MaxOutputTokens int                 `json:"max_output_tokens"`
	Tools           []any               `json:"tools,omitempty"`
	PromptCacheKey  string              `json:"prompt_cache_key,omitempty"`
	Text            *responseTextConfig `json:"text,omitempty"`
}

type responseTextConfig struct {
	Format responseJSONSchema `json:"format"`
}

type responseJSONSchema struct {
	Type   string          `json:"type"`
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict"`
}

type reasoningConfig struct {
	Effort  string `json:"effort"`
	Summary string `json:"summary,omitempty"`
}

type responseTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type responseToolSearch struct {
	Type        string          `json:"type"`
	Execution   string          `json:"execution"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type inputToolSearchCall struct {
	Type      string          `json:"type"`
	Execution string          `json:"execution"`
	CallID    string          `json:"call_id"`
	Arguments json.RawMessage `json:"arguments"`
}

type inputToolSearchOutput struct {
	Type      string         `json:"type"`
	Execution string         `json:"execution"`
	CallID    string         `json:"call_id"`
	Status    string         `json:"status"`
	Tools     []responseTool `json:"tools"`
}

type inputMessage struct {
	Type    string      `json:"type"`
	Role    string      `json:"role"`
	Content []inputText `json:"content"`
}

type inputText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type inputFunctionCall struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type inputFunctionOutput struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

// responseSnapshot 同时用于流式事件快照与非流式完整响应解码。
type responseSnapshot struct {
	ID                string                     `json:"id"`
	Object            string                     `json:"object"`
	CreatedAt         float64                    `json:"created_at"`
	Model             string                     `json:"model"`
	ParallelToolCalls bool                       `json:"parallel_tool_calls"`
	ToolChoice        json.RawMessage            `json:"tool_choice"`
	Tools             []json.RawMessage          `json:"tools"`
	Status            *string                    `json:"status"`
	Output            []responseOutput           `json:"output"`
	IncompleteDetails *responseIncompleteDetails `json:"incomplete_details"`
	Error             *responseError             `json:"error"`
	Usage             *json.RawMessage           `json:"usage"`
}

type responseIncompleteDetails struct {
	Reason *string `json:"reason"`
}

type responseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type responseUsage struct {
	InputTokens        *int64                      `json:"input_tokens"`
	OutputTokens       *int64                      `json:"output_tokens"`
	InputTokensDetails *responseInputTokensDetails `json:"input_tokens_details"`
}

type responseInputTokensDetails struct {
	CachedTokens *int64 `json:"cached_tokens"`
}

// UnmarshalJSON 校验快照身份与状态合法性；可选用量由 Decoder 独立处理。
func (r *responseSnapshot) UnmarshalJSON(data []byte) error {
	type wire responseSnapshot
	if err := decodeObject(data, (*wire)(r), "id", "object", "created_at", "model", "status", "output"); err != nil {
		return err
	}
	if r.ID == "" || r.Model == "" || r.Object != objectResponse {
		return errors.New("responses invalid snapshot identity")
	}
	if r.Status != nil {
		switch *r.Status {
		case statusQueued, statusInProgress, statusCompleted, statusFailed, statusIncomplete, statusCancelled:
		default:
			return errors.New("responses invalid status")
		}
	}
	if r.Error != nil && (r.Error.Code == "" || r.Error.Message == "") {
		return errors.New("responses invalid error details")
	}
	return nil
}

func classifyResponsesError(code, message string) error {
	retryable := isRetryableResponsesError(code)
	if code == "" {
		return httpclient.ProviderError(nil, retryable, fmt.Errorf("responses upstream error: %s", message))
	}
	return httpclient.ProviderError(
		nil,
		retryable,
		fmt.Errorf("responses upstream error (%s): %s", code, message),
	)
}

func isRetryableResponsesError(code string) bool {
	switch strings.ToLower(code) {
	case "server_error", "rate_limit_exceeded", "too_many_requests", "service_unavailable",
		"timeout", "overloaded", "internal_error":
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
		return nil, errors.New("responses schema requires an object")
	}
	return fields, nil
}

func validateRequiredFields(fields map[string]json.RawMessage, required ...string) error {
	for _, name := range required {
		if raw := fields[name]; len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("responses missing or null field %q", name)
		}
	}
	return nil
}

// decodeObject 只验证明确的必填字段，允许官方增加附加字段；null 不代替必填零值。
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
