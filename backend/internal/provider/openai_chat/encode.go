package openaichat

import (
	"encoding/json"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/shared"

	"praxis/core"
	"praxis/internal/provider"
)

const (
	reasoningLevelOff      = "off"
	maxTokensFieldLegacy   = "max_tokens"
	reasoningFormatEffort  = "effort"
	reasoningFormatContent = "reasoning_content"
	reasoningFormatNone    = "none"
)

// buildParams 按 ModelCapabilities 构造 OpenAI Chat Completions 请求参数，兼容官方端点与第三方中转站。
func buildParams(req provider.Request, stream bool) (openai.ChatCompletionNewParams, bool) {
	caps := req.Model.Capabilities
	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(req.Model.ModelID),
		Messages: encodeMessages(req.SystemPrompt, req.Messages, req.Model),
	}
	if strings.EqualFold(strings.TrimSpace(caps.MaxTokensField), maxTokensFieldLegacy) {
		params.MaxTokens = openai.Int(int64(req.Model.MaxOutputTokens))
	} else {
		params.MaxCompletionTokens = openai.Int(int64(req.Model.MaxOutputTokens))
	}
	if req.PromptCacheKey != "" && caps.PromptCacheEnabled(true) {
		params.PromptCacheKey = openai.String(req.PromptCacheKey)
	}
	if stream && caps.StreamIncludeUsageEnabled(true) {
		params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: openai.Bool(true),
		}
	}

	reasoningFormat := strings.ToLower(strings.TrimSpace(caps.ReasoningFormat))
	if reasoning := strings.TrimSpace(req.Model.ReasoningLevel); reasoning != "" &&
		reasoning != reasoningLevelOff &&
		(reasoningFormat == "" || reasoningFormat == reasoningFormatEffort) {
		params.ReasoningEffort = shared.ReasoningEffort(reasoning)
	}

	if schema := req.OutputSchema; schema != nil {
		schemaObj := schema.SchemaObject
		if schemaObj == nil {
			schemaObj = provider.DecodeSchemaObject(schema.Schema)
		}
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
				JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   schema.Name,
					Schema: schemaObj,
					Strict: openai.Bool(caps.StrictSchemaEnabled(true)),
				},
			},
		}
	}

	strictTools := caps.StrictSchemaEnabled(false)
	if len(req.Tools) > 0 {
		params.Tools = make([]openai.ChatCompletionToolUnionParam, 0, len(req.Tools))
		for _, tool := range req.Tools {
			fn := shared.FunctionDefinitionParam{
				Name:        tool.Name,
				Description: openai.String(tool.Description),
				Parameters:  shared.FunctionParameters(provider.DecodeSchemaObject(tool.InputSchema)),
			}
			if strictTools {
				fn.Strict = openai.Bool(true)
			}
			params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(fn))
		}
	}
	return params, len(req.Tools) > 0
}

func encodeMessages(
	systemPrompt string,
	entries []provider.Message,
	target core.ModelSpec,
) []openai.ChatCompletionMessageParamUnion {
	messages := make([]openai.ChatCompletionMessageParamUnion, 0, len(entries)+1)
	if systemPrompt != "" {
		messages = append(messages, openai.SystemMessage(systemPrompt))
	}
	ids := provider.NormalizeToolCallIDs(entries)
	replayReasoning := !strings.EqualFold(strings.TrimSpace(target.Capabilities.ReasoningFormat), reasoningFormatNone)
	for _, entry := range entries {
		messages = append(messages, encodeEntryMessages(entry, target, ids, replayReasoning)...)
	}
	return messages
}

type rawAssistantToolCall struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function rawAssistantFunction `json:"function"`
}

type rawAssistantFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type rawAssistantReasoningMessage struct {
	Role             string                 `json:"role"`
	Content          *string                `json:"content,omitempty"`
	ReasoningContent string                 `json:"reasoning_content"`
	ToolCalls        []rawAssistantToolCall `json:"tool_calls,omitempty"`
}

func encodeEntryMessages(
	entry provider.Message,
	target core.ModelSpec,
	ids map[string]string,
	replayReasoning bool,
) []openai.ChatCompletionMessageParamUnion {
	if entry.Role == "" || len(entry.Blocks) == 0 {
		return nil
	}

	var reasoningText string
	if replayReasoning &&
		entry.Role == core.RoleAssistant &&
		provider.CanReplayReasoningState(target, entry.ReasoningState) {
		_ = json.Unmarshal(entry.ReasoningState.Payload, &reasoningText)
	}

	var (
		messages  []openai.ChatCompletionMessageParamUnion
		text      strings.Builder
		hasText   bool
		toolCalls []openai.ChatCompletionMessageToolCallUnionParam
		rawCalls  []rawAssistantToolCall
	)
	flush := func() {
		if !hasText && len(toolCalls) == 0 {
			return
		}
		switch entry.Role {
		case core.RoleUser:
			if hasText {
				messages = append(messages, openai.UserMessage(text.String()))
			}
		case core.RoleAssistant:
			if reasoningText != "" && len(rawCalls) > 0 {
				rawMsg := rawAssistantReasoningMessage{
					Role:             "assistant",
					ReasoningContent: reasoningText,
					ToolCalls:        rawCalls,
				}
				if hasText {
					contentStr := text.String()
					rawMsg.Content = &contentStr
				}
				if encoded, err := json.Marshal(rawMsg); err == nil {
					messages = append(
						messages,
						param.Override[openai.ChatCompletionMessageParamUnion](json.RawMessage(encoded)),
					)
					reasoningText = ""
					text.Reset()
					hasText = false
					toolCalls = nil
					rawCalls = nil
					return
				}
			}
			assistant := openai.ChatCompletionAssistantMessageParam{
				ToolCalls: toolCalls,
			}
			if hasText {
				assistant.Content.OfString = openai.String(text.String())
			}
			messages = append(messages, openai.ChatCompletionMessageParamUnion{
				OfAssistant: &assistant,
			})
		}
		text.Reset()
		hasText = false
		toolCalls = nil
		rawCalls = nil
	}

	for _, block := range entry.Blocks {
		switch block.Kind {
		case core.BlockThinking:
			continue
		case core.BlockText:
			if block.Text != "" {
				text.WriteString(block.Text)
				hasText = true
			}
		case core.BlockToolCall:
			callID := ids[block.ToolCallID]
			argsText := string(block.ToolInput)
			toolCalls = append(toolCalls, openai.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: callID,
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      block.ToolName,
						Arguments: argsText,
					},
				},
			})
			rawCalls = append(rawCalls, rawAssistantToolCall{
				ID:   callID,
				Type: "function",
				Function: rawAssistantFunction{
					Name:      block.ToolName,
					Arguments: argsText,
				},
			})
		case core.BlockToolResult:
			flush()
			messages = append(messages, openai.ToolMessage(block.Text, ids[block.ToolCallID]))
		}
	}
	flush()
	return messages
}
