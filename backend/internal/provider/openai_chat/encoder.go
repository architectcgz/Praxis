package openaichat

import (
	"encoding/json"
	"fmt"

	"praxis/core"
	"praxis/internal/provider"
)

// buildPayload 共享非流式与流式请求编码，仅切换 stream 标志与 stream_options。
func buildPayload(request provider.Request, stream bool) ([]byte, bool, error) {
	messages := encodeMessages(request.SystemPrompt, request.Messages)
	payload := chatRequest{
		Model:               request.Model.ModelID,
		Messages:            messages,
		Stream:              stream,
		MaxCompletionTokens: request.Model.MaxOutputTokens,
		N:                   1,
		// 同一会话的多轮请求共用路由 key，不随单次 Run 或请求变化。
		PromptCacheKey: request.PromptCacheKey,
	}
	if stream {
		payload.StreamOptions = &chatStreamOptions{IncludeUsage: true}
	}
	if schema := request.OutputSchema; schema != nil {
		payload.ResponseFormat = &chatResponseFormat{
			Type: responseFormatJSONSchema,
			JSONSchema: chatJSONSchema{
				Name:   schema.Name,
				Schema: schema.Schema,
				Strict: true,
			},
		}
	}
	if reasoning := request.Model.ReasoningLevel; reasoning != "" && reasoning != reasoningLevelOff {
		payload.ReasoningEffort = reasoning
	}
	activeTools := provider.ActiveTools(request)
	if len(activeTools) > 0 {
		payload.Tools = make([]chatTool, 0, len(activeTools))
		for _, tool := range activeTools {
			payload.Tools = append(payload.Tools, chatTool{
				Type: toolTypeFunction,
				Function: chatFunctionDefinition{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  json.RawMessage(tool.InputSchema),
				},
			})
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, false, fmt.Errorf("encode openai chat request: %w", err)
	}
	return encoded, len(activeTools) > 0, nil
}

// encodeMessages 编码系统提示词与历史消息，跳过 thinking 与不回传的 reasoning_state。
func encodeMessages(systemPrompt string, entries []core.HistoryEntry) []chatMessage {
	messages := make([]chatMessage, 0, len(entries)+1)
	if systemPrompt != "" {
		messages = append(messages, chatMessage{
			Role:    roleSystem,
			Content: &systemPrompt,
		})
	}
	ids := provider.NormalizeToolCallIDs(entries)
	for _, entry := range entries {
		messages = append(messages, encodeEntryMessages(entry, ids)...)
	}
	return messages
}

func encodeEntryMessages(entry core.HistoryEntry, ids map[string]string) []chatMessage {
	entryRole, blocks := provider.DialogueOf(entry)
	wireRole := mapWireRole(entryRole)

	var messages []chatMessage
	current := chatMessage{Role: wireRole}
	flush := func() {
		if current.Content != nil || len(current.ToolCalls) > 0 {
			messages = append(messages, current)
			current = chatMessage{Role: wireRole}
		}
	}

	for _, block := range blocks {
		switch block.Kind {
		case core.ContentBlockThinking, core.ContentBlockReasoningState:
			continue
		case core.ContentBlockText:
			if current.Content == nil {
				current.Content = new(block.Text)
			} else {
				*current.Content += block.Text
			}
		case core.ContentBlockToolCall:
			current.ToolCalls = append(current.ToolCalls, chatToolCall{
				ID:   ids[block.CallID],
				Type: toolTypeFunction,
				Function: chatFunctionCall{
					Name:      block.Name,
					Arguments: block.Input,
				},
			})
		case core.ContentBlockToolResult:
			flush()
			messages = append(messages, chatMessage{
				Role:       roleTool,
				ToolCallID: ids[block.CallID],
				Content:    new(block.Text),
			})
		}
	}
	flush()
	return messages
}

func mapWireRole(role core.MessageRole) string {
	switch role {
	case core.MessageRoleUser:
		return roleUser
	case core.MessageRoleAssistant:
		return roleAssistant
	case core.MessageRoleTool:
		return roleTool
	default:
		return ""
	}
}
