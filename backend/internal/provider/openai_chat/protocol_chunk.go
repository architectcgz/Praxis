package openaichat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"praxis/internal/provider"
)

// chatCompletionChunk 保持官方流分片结构；通过 ID 关联分片，可空字段不补默认值。
type chatCompletionChunk struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	Created           *int64                 `json:"created"`
	Model             string                 `json:"model"`
	Choices           []chatCompletionChoice `json:"choices"`
	Usage             *json.RawMessage       `json:"usage"`
	ServiceTier       *string                `json:"service_tier"`
	SystemFingerprint *string                `json:"system_fingerprint"`
	Obfuscation       *string                `json:"obfuscation"`
}

type chatCompletionChoice struct {
	Index        *int                 `json:"index"`
	Delta        *chatCompletionDelta `json:"delta"`
	FinishReason *string              `json:"finish_reason"`
}

type chatCompletionDelta struct {
	Role      *string                       `json:"role"`
	Content   *string                       `json:"content"`
	Refusal   *string                       `json:"refusal"`
	ToolCalls []chatCompletionToolCallDelta `json:"tool_calls"`
}

type chatCompletionToolCallDelta struct {
	Index    *int               `json:"index"`
	ID       *string            `json:"id"`
	Type     *string            `json:"type"`
	Function *chatFunctionDelta `json:"function"`
}

type chatFunctionDelta struct {
	Name      *string `json:"name"`
	Arguments *string `json:"arguments"`
}

type chatCompletionUsage struct {
	PromptTokens        *int64                   `json:"prompt_tokens"`
	CompletionTokens    *int64                   `json:"completion_tokens"`
	PromptTokensDetails *chatPromptTokensDetails `json:"prompt_tokens_details"`
}

type chatPromptTokensDetails struct {
	CachedTokens *int64 `json:"cached_tokens"`
}

type chatError struct {
	Type    string  `json:"type"`
	Message string  `json:"message"`
	Code    *string `json:"code"`
	Param   *string `json:"param"`
}

func decodeChunk(data []byte) (chatCompletionChunk, error) {
	var chunk chatCompletionChunk
	fields, err := parseJSONObject(data)
	if err != nil {
		return chunk, err
	}
	if hasErr, err := decodeChatErrorEnvelope(fields); hasErr {
		return chunk, err
	}
	if err := validateRequiredFields(fields, "id", "object", "created", "model", "choices"); err != nil {
		return chunk, err
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return chunk, err
	}
	if chunk.Object != objectChatCompletionChunk || chunk.ID == "" || chunk.Model == "" || *chunk.Created < 0 {
		return chunk, errors.New("openai chat invalid chunk identity")
	}
	if len(chunk.Choices) > 1 {
		return chunk, errors.New("openai chat only supports choice index 0")
	}
	for _, choice := range chunk.Choices {
		if choice.Index == nil || *choice.Index != 0 || choice.Delta == nil {
			return chunk, errors.New("openai chat invalid choice schema")
		}
		if choice.Delta.Role != nil && *choice.Delta.Role != roleAssistant {
			return chunk, errors.New("openai chat invalid delta role")
		}
		if choice.FinishReason != nil && mapStopReason(*choice.FinishReason) == provider.StopUnknown {
			return chunk, errors.New("openai chat unsupported finish_reason")
		}
		for _, call := range choice.Delta.ToolCalls {
			if call.Index == nil || *call.Index < 0 ||
				(call.Type != nil && *call.Type != toolTypeFunction) ||
				(call.ID != nil && *call.ID == "") {
				return chunk, errors.New("openai chat invalid tool delta")
			}
		}
	}
	return chunk, nil
}

// UnmarshalJSON 在协议边界拒绝废弃接口和当前无法无损表示的音频字段。
func (d *chatCompletionDelta) UnmarshalJSON(data []byte) error {
	fields, err := parseJSONObject(data)
	if err != nil {
		return err
	}
	for _, name := range []string{"function_call", "audio"} {
		if raw := fields[name]; len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("openai chat unsupported delta field %q", name)
		}
	}
	if err := rejectNullFields(fields, "tool_calls"); err != nil {
		return err
	}
	type wire chatCompletionDelta
	return json.Unmarshal(data, (*wire)(d))
}

// UnmarshalJSON 可选不代表可空，工具分片只允许省略尚未到达的字段。
func (d *chatCompletionToolCallDelta) UnmarshalJSON(data []byte) error {
	fields, err := parseJSONObject(data)
	if err != nil {
		return err
	}
	if err := rejectNullFields(fields, "id", "type", "function"); err != nil {
		return err
	}
	if err := validateRequiredFields(fields, "index"); err != nil {
		return err
	}
	type wire chatCompletionToolCallDelta
	return json.Unmarshal(data, (*wire)(d))
}

// UnmarshalJSON 函数名与参数均可独立到达，但提供时必须是字符串。
func (d *chatFunctionDelta) UnmarshalJSON(data []byte) error {
	fields, err := parseJSONObject(data)
	if err != nil {
		return err
	}
	if err := rejectNullFields(fields, "name", "arguments"); err != nil {
		return err
	}
	type wire chatFunctionDelta
	return json.Unmarshal(data, (*wire)(d))
}
