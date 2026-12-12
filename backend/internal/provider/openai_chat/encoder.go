package openaichat

import (
	"encoding/json"
	"errors"
	"fmt"

	"praxis/core"
	"praxis/internal/provider"
)

// buildPayload 共享非流式与流式请求编码，仅切换 stream 标志与 stream_options。
func buildPayload(request provider.Request, stream bool) ([]byte, bool, error) {
	messages, err := encodeMessages(request.SystemPrompt, request.Messages)
	if err != nil {
		return nil, false, err
	}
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
func encodeMessages(systemPrompt string, entries []core.HistoryEntry) ([]chatMessage, error) {
	messages := make([]chatMessage, 0, len(entries)+1)
	if systemPrompt != "" {
		messages = append(messages, chatMessage{
			Role:    roleSystem,
			Content: &systemPrompt,
		})
	}
	ids := provider.NormalizeToolCallIDs(entries)
	for index, entry := range entries {
		encoded, err := encodeEntryMessages(entry, ids)
		if err != nil {
			return nil, fmt.Errorf("openai chat context entry %d: %w", index, err)
		}
		messages = append(messages, encoded...)
	}
	return messages, nil
}

func encodeEntryMessages(entry core.HistoryEntry, ids map[string]string) ([]chatMessage, error) {
	entryRole, blocks := provider.DialogueOf(entry)
	if entryRole == "" || len(blocks) == 0 {
		return nil, nil
	}
	wireRole, err := mapWireRole(entryRole)
	if err != nil {
		return nil, err
	}

	var messages []chatMessage
	current := chatMessage{Role: wireRole}
	flush := func() {
		if current.Content != nil || len(current.ToolCalls) > 0 {
			messages = append(messages, current)
			current = chatMessage{Role: wireRole}
		}
	}

	for blockIndex, block := range blocks {
		if entryRole == core.MessageRoleTool && block.Kind != core.ContentBlockToolResult {
			return nil, errors.New("tool role requires tool results")
		}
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
			if entryRole != core.MessageRoleAssistant {
				return nil, errors.New("tool call requires assistant role")
			}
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
		default:
			return nil, fmt.Errorf("context block %d has unsupported kind %q", blockIndex, block.Kind)
		}
	}
	flush()
	return messages, nil
}

func mapWireRole(role core.MessageRole) (string, error) {
	switch role {
	case core.MessageRoleUser:
		return roleUser, nil
	case core.MessageRoleAssistant:
		return roleAssistant, nil
	case core.MessageRoleTool:
		return roleTool, nil
	default:
		return "", fmt.Errorf("openai chat unsupported message role %q", role)
	}
}
