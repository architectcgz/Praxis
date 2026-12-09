package openairesponses

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

type encodedRequest struct {
	payload         []byte
	allowTools      bool
	allowToolSearch bool
}

// buildPayload 共享非流式与流式请求编码，仅切换 stream 标志。
func buildPayload(request provider.Request, stream bool) (encodedRequest, error) {
	deferredByName := make(map[string]tools.ToolDefinition, len(request.DeferredTools))
	for _, tool := range request.DeferredTools {
		deferredByName[tool.Name] = tool
	}
	input, delivered, err := encodeMessages(request.SystemPrompt, request.Messages, request.Model, deferredByName)
	if err != nil {
		return encodedRequest{}, err
	}
	if len(input) == 0 {
		return encodedRequest{}, errors.New("openai responses input is required")
	}

	payload := requestPayload{
		Model:           request.Model.ModelID,
		Input:           input,
		Stream:          stream,
		Store:           false,
		Include:         []string{includeEncryptedReasoning},
		MaxOutputTokens: request.MaxOutputTokens,
		// 同一会话的多轮请求共用路由 key，不随单次 Run 或请求变化。
		PromptCacheKey: request.PromptCacheKey,
	}
	if schema := request.OutputSchema; schema != nil {
		payload.Text = &responseTextConfig{
			Format: responseJSONSchema{
				Type:   formatTypeJSONSchema,
				Name:   schema.Name,
				Schema: schema.Schema,
				Strict: true,
			},
		}
	}
	if reasoning := request.Model.ReasoningLevel; reasoning != "" && reasoning != reasoningLevelOff {
		payload.Reasoning = &reasoningConfig{
			Effort:  reasoning,
			Summary: reasoningSummaryAuto,
		}
	}

	allowToolSearch := false
	if len(request.Tools) > 0 {
		payload.Tools = make([]any, 0, len(request.Tools))
		for _, tool := range request.Tools {
			if len(request.DeferredTools) > 0 && tool.Name == tools.ToolNameLoadTools {
				allowToolSearch = true
				payload.Tools = append(payload.Tools, responseToolSearch{
					Type:        toolTypeToolSearch,
					Execution:   executionClient,
					Description: tool.Description,
					Parameters:  json.RawMessage(tool.InputSchema),
				})
				continue
			}
			payload.Tools = append(payload.Tools, responseTool{
				Type:        toolTypeFunction,
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  json.RawMessage(tool.InputSchema),
			})
		}
	}
	loadedNames := make(map[string]bool, len(request.LoadedTools))
	for _, name := range request.LoadedTools {
		loadedNames[name] = true
	}
	// 历史搜索结果中缺少定义的已加载工具必须在顶层补齐，不依赖初始工具列表非空。
	for _, tool := range request.DeferredTools {
		if !loadedNames[tool.Name] || delivered[tool.Name] {
			continue
		}
		payload.Tools = append(payload.Tools, responseTool{
			Type:        toolTypeFunction,
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  json.RawMessage(tool.InputSchema),
		})
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return encodedRequest{}, fmt.Errorf("encode openai responses request: %w", err)
	}
	return encodedRequest{
		payload:         encoded,
		allowTools:      len(payload.Tools) > 0 || len(delivered) > 0,
		allowToolSearch: allowToolSearch,
	}, nil
}

// encodeMessages 按原始顺序编码 input items，仅重放与目标模型身份完全一致的推理状态。
func encodeMessages(
	systemPrompt string,
	entries []core.HistoryEntry,
	target core.ModelConfig,
	deferredByName map[string]tools.ToolDefinition,
) ([]json.RawMessage, map[string]bool, error) {
	var input []json.RawMessage
	delivered := make(map[string]bool)
	if systemPrompt != "" {
		item, err := json.Marshal(inputMessage{
			Type: itemTypeMessage,
			Role: roleSystem,
			Content: []inputText{
				{Type: partTypeInputText, Text: systemPrompt},
			},
		})
		if err != nil {
			return nil, nil, err
		}
		input = append(input, item)
	}
	ids := provider.NormalizeToolCallIDs(entries)
	for index, entry := range entries {
		items, err := encodeEntryItems(entry, target, ids, deferredByName, delivered)
		if err != nil {
			return nil, nil, fmt.Errorf("openai responses context entry %d: %w", index, err)
		}
		input = append(input, items...)
	}
	return input, delivered, nil
}

func encodeEntryItems(
	entry core.HistoryEntry,
	target core.ModelConfig,
	ids map[string]string,
	deferredByName map[string]tools.ToolDefinition,
	delivered map[string]bool,
) ([]json.RawMessage, error) {
	entryRole, blocks := provider.DialogueOf(entry)
	if entryRole == "" || len(blocks) == 0 {
		return nil, nil
	}
	wireRole, err := mapInputRole(entryRole)
	if err != nil {
		return nil, err
	}

	var items []json.RawMessage
	var text strings.Builder
	flushText := func() error {
		if text.Len() == 0 {
			return nil
		}
		// 官方 EasyInputMessage 的历史 assistant 文本同样使用 input_text。
		encoded, marshalErr := json.Marshal(inputMessage{
			Type: itemTypeMessage,
			Role: wireRole,
			Content: []inputText{
				{Type: partTypeInputText, Text: text.String()},
			},
		})
		if marshalErr != nil {
			return marshalErr
		}
		items = append(items, encoded)
		text.Reset()
		return nil
	}

	for blockIndex, block := range blocks {
		if entryRole == core.MessageRoleTool && block.Kind != core.ContentBlockToolResult {
			return nil, errors.New("responses tool role requires tool results")
		}
		if block.Kind == core.ContentBlockThinking {
			continue
		}
		if block.Kind == core.ContentBlockText {
			text.WriteString(block.Text)
			continue
		}
		if err := flushText(); err != nil {
			return nil, err
		}
		raw, keep, err := encodeNonTextBlock(entryRole, block, target, ids, deferredByName, delivered)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", blockIndex, err)
		}
		if keep {
			items = append(items, raw)
		}
	}
	if err := flushText(); err != nil {
		return nil, err
	}
	return items, nil
}

func encodeNonTextBlock(
	entryRole core.MessageRole,
	block core.ContentBlock,
	target core.ModelConfig,
	ids map[string]string,
	deferredByName map[string]tools.ToolDefinition,
	delivered map[string]bool,
) (json.RawMessage, bool, error) {
	switch block.Kind {
	case core.ContentBlockToolCall:
		if entryRole != core.MessageRoleAssistant {
			return nil, false, errors.New("responses function call requires assistant role")
		}
		if len(deferredByName) > 0 && block.Name == tools.ToolNameLoadTools {
			args, err := compactJSONObject(json.RawMessage(block.Input))
			if err != nil {
				// 失败调用的参数原文可能不是对象，搜索调用重放仍须满足协议结构。
				args = "{}"
			}
			encoded, err := json.Marshal(inputToolSearchCall{
				Type:      itemTypeToolSearchCall,
				Execution: executionClient,
				CallID:    ids[block.CallID],
				Arguments: json.RawMessage(args),
			})
			return encoded, err == nil, err
		}
		encoded, err := json.Marshal(inputFunctionCall{
			Type:      itemTypeFunctionCall,
			CallID:    ids[block.CallID],
			Name:      block.Name,
			Arguments: block.Input,
		})
		return encoded, err == nil, err

	case core.ContentBlockToolResult:
		if len(deferredByName) > 0 && block.Name == tools.ToolNameLoadTools {
			resolved := make([]responseTool, 0, len(block.LoadedTools))
			if block.Error == nil {
				for _, name := range block.LoadedTools {
					if tool, ok := deferredByName[name]; ok {
						resolved = append(resolved, responseTool{
							Type:        toolTypeFunction,
							Name:        tool.Name,
							Description: tool.Description,
							Parameters:  json.RawMessage(tool.InputSchema),
						})
						delivered[name] = true
					}
				}
			}
			encoded, err := json.Marshal(inputToolSearchOutput{
				Type:      itemTypeToolSearchOutput,
				Execution: executionClient,
				CallID:    ids[block.CallID],
				Status:    statusCompleted,
				Tools:     resolved,
			})
			return encoded, err == nil, err
		}
		encoded, err := json.Marshal(inputFunctionOutput{
			Type:   itemTypeFunctionCallOutput,
			CallID: ids[block.CallID],
			Output: block.Text,
		})
		return encoded, err == nil, err

	case core.ContentBlockReasoningState:
		if !provider.CanReplayReasoningState(target, block.State) {
			return nil, false, nil
		}
		return block.State.Payload, true, nil

	default:
		return nil, false, fmt.Errorf("unsupported block kind %q", block.Kind)
	}
}

func mapInputRole(role core.MessageRole) (string, error) {
	switch role {
	case core.MessageRoleUser:
		return roleUser, nil
	case core.MessageRoleAssistant:
		return roleAssistant, nil
	case core.MessageRoleTool:
		return "", nil
	default:
		return "", fmt.Errorf("responses unsupported message role %q", role)
	}
}

func sensitiveStateValues(entries []core.HistoryEntry) []string {
	var values []string
	for _, entry := range entries {
		_, blocks := provider.DialogueOf(entry)
		for _, block := range blocks {
			if block.Kind != core.ContentBlockReasoningState || block.State == nil {
				continue
			}
			var item struct {
				EncryptedContent string `json:"encrypted_content"`
			}
			if json.Unmarshal(block.State.Payload, &item) == nil && item.EncryptedContent != "" {
				values = append(values, item.EncryptedContent)
			}
		}
	}
	return values
}
