package openaichat

import (
	"fmt"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/shared"

	"praxis/core"
	"praxis/internal/provider"
)

const reasoningLevelOff = "off"

// buildParams 共享非流式与流式请求编码，仅在流式模式下附加 stream_options.include_usage。
func buildParams(request provider.Request, stream bool) (openai.ChatCompletionNewParams, bool, error) {
	params := openai.ChatCompletionNewParams{
		Model:               shared.ChatModel(request.Model.ModelID),
		Messages:            encodeMessages(request.SystemPrompt, request.Messages),
		N:                   openai.Int(1),
		MaxCompletionTokens: openai.Int(int64(request.Model.MaxOutputTokens)),
	}
	if request.PromptCacheKey != "" {
		// 同一会话的多轮请求共用路由 key，不随单次 Run 或请求变化。
		params.PromptCacheKey = openai.String(request.PromptCacheKey)
	}
	if stream {
		params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: openai.Bool(true),
		}
	}
	if reasoning := request.Model.ReasoningLevel; reasoning != "" && reasoning != reasoningLevelOff {
		params.ReasoningEffort = shared.ReasoningEffort(reasoning)
	}
	if schema := request.OutputSchema; schema != nil {
		schemaObj, err := provider.DecodeSchemaObject(schema.Schema)
		if err != nil {
			return openai.ChatCompletionNewParams{}, false, fmt.Errorf("encode openai chat output schema: %w", err)
		}
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
				JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   schema.Name,
					Schema: schemaObj,
					Strict: openai.Bool(true),
				},
			},
		}
	}

	activeTools := provider.ActiveTools(request)
	if len(activeTools) > 0 {
		params.Tools = make([]openai.ChatCompletionToolUnionParam, 0, len(activeTools))
		for _, tool := range activeTools {
			schemaObj, err := provider.DecodeSchemaObject(tool.InputSchema)
			if err != nil {
				return openai.ChatCompletionNewParams{}, false, fmt.Errorf(
					"encode openai chat tool %q schema: %w",
					tool.Name,
					err,
				)
			}
			params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
				Name:        tool.Name,
				Description: openai.String(tool.Description),
				Parameters:  shared.FunctionParameters(schemaObj),
			}))
		}
	}
	return params, len(activeTools) > 0, nil
}

// encodeMessages 编码系统提示词与历史消息，跳过 thinking 与不回传的 reasoning_state。
func encodeMessages(systemPrompt string, entries []core.HistoryEntry) []openai.ChatCompletionMessageParamUnion {
	messages := make([]openai.ChatCompletionMessageParamUnion, 0, len(entries)+1)
	messages = append(messages, openai.SystemMessage(systemPrompt))
	ids := provider.NormalizeToolCallIDs(entries)
	for _, entry := range entries {
		messages = append(messages, encodeEntryMessages(entry, ids)...)
	}
	return messages
}

func encodeEntryMessages(
	entry core.HistoryEntry,
	ids map[string]string,
) []openai.ChatCompletionMessageParamUnion {
	entryRole, blocks := provider.DialogueOf(entry)
	if entryRole == "" || len(blocks) == 0 {
		return nil
	}

	var (
		messages  []openai.ChatCompletionMessageParamUnion
		text      strings.Builder
		hasText   bool
		toolCalls []openai.ChatCompletionMessageToolCallUnionParam
	)
	flush := func() {
		if !hasText && len(toolCalls) == 0 {
			return
		}
		switch entryRole {
		case core.MessageRoleUser:
			if hasText {
				messages = append(messages, openai.UserMessage(text.String()))
			}
		case core.MessageRoleAssistant:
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
	}

	for _, block := range blocks {
		switch block.Kind {
		case core.ContentBlockThinking, core.ContentBlockReasoningState:
			continue
		case core.ContentBlockText:
			text.WriteString(block.Text)
			hasText = true
		case core.ContentBlockToolCall:
			toolCalls = append(toolCalls, openai.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: ids[block.CallID],
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      block.Name,
						Arguments: block.Input,
					},
				},
			})
		case core.ContentBlockToolResult:
			flush()
			messages = append(messages, openai.ToolMessage(block.Text, ids[block.CallID]))
		}
	}
	flush()
	return messages
}
