package anthropicmessages

import (
	"encoding/json"
	"errors"
	"fmt"

	"praxis/core"
	"praxis/internal/provider"
)

type anthropicContext struct {
	System     string
	Messages   []anthropicMessage
	Referenced map[string]bool
}

type encodedBlock struct {
	role       string
	raw        json.RawMessage
	toolResult bool
}

// buildPayload 共享非流式与流式请求编码，仅切换 stream 标志。
func buildPayload(request provider.Request, stream bool) ([]byte, bool, error) {
	deferredNames := make(map[string]bool, len(request.DeferredTools))
	for _, tool := range request.DeferredTools {
		deferredNames[tool.Name] = true
	}
	encodedContext, err := encodeMessages(request.SystemPrompt, request.Messages, request.Model, deferredNames)
	if err != nil {
		return nil, false, err
	}

	body := anthropicRequest{
		Model:     request.Model.ModelID,
		Messages:  encodedContext.Messages,
		System:    encodedContext.System,
		Stream:    stream,
		MaxTokens: request.MaxOutputTokens,
		// 自动缓存随对话增长推进断点，复用工具定义与系统提示词前缀。
		CacheControl: anthropicCacheControl{Type: cacheControlEphemeral},
	}
	if request.Model.Thinking.Mode != "" {
		body.Thinking = &anthropicThinking{
			Type:         request.Model.Thinking.Mode,
			BudgetTokens: request.Model.Thinking.BudgetTokens,
		}
	}
	// 推理等级已在配置边界校验并固定，此处仅映射协议字段。
	if reasoning := request.Model.ReasoningLevel; reasoning != "" {
		if reasoning == reasoningLevelOff {
			body.Thinking = &anthropicThinking{Type: thinkingModeDisabled}
		} else {
			body.OutputConfig = &anthropicOutputConfig{Effort: reasoning}
		}
	}
	// 摘要与审核等请求会缩小输出上限，需确认最终启用中的 thinking 预算严格小于 max_tokens。
	if body.Thinking != nil && body.Thinking.Type == thinkingModeEnabled &&
		body.Thinking.BudgetTokens >= request.MaxOutputTokens {
		return nil, false, errors.New("thinking budget must be less than request max output tokens")
	}

	if schema := request.OutputSchema; schema != nil {
		// 格式与 effort 共用 output_config，追加格式时保留已选推理强度。
		if body.OutputConfig == nil {
			body.OutputConfig = &anthropicOutputConfig{}
		}
		body.OutputConfig.Format = &anthropicJSONSchema{
			Type:   formatTypeJSONSchema,
			Schema: schema.Schema,
		}
	}
	for _, tool := range request.Tools {
		body.Tools = append(body.Tools, anthropicToolDefinition{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: json.RawMessage(tool.InputSchema),
		})
	}
	loadedNames := make(map[string]bool, len(request.LoadedTools))
	for _, name := range request.LoadedTools {
		loadedNames[name] = true
	}
	// 历史中仍有 tool_reference 的工具顶层保留 defer_loading，无引用的已加载工具直接发送常规定义。
	for _, tool := range request.DeferredTools {
		body.Tools = append(body.Tools, anthropicToolDefinition{
			Name:         tool.Name,
			Description:  tool.Description,
			InputSchema:  json.RawMessage(tool.InputSchema),
			DeferLoading: !loadedNames[tool.Name] || encodedContext.Referenced[tool.Name],
		})
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, false, fmt.Errorf("encode anthropic request: %w", err)
	}
	return payload, len(body.Tools) > 0, nil
}

// encodeMessages 将历史块平铺编码并按相邻同角色合并消息；tool_result 仅影响自身角色并排在用户正文前。
func encodeMessages(
	systemPrompt string,
	entries []core.HistoryEntry,
	target core.ModelConfig,
	deferred map[string]bool,
) (anthropicContext, error) {
	result := anthropicContext{
		System:     systemPrompt,
		Referenced: make(map[string]bool),
	}
	ids := provider.NormalizeToolCallIDs(entries)

	var currentRole string
	var content, toolResults []json.RawMessage
	flushMessage := func() {
		if currentRole == "" {
			return
		}
		// 合并相邻同角色块后，工具回执必须位于用户正文之前。
		if len(toolResults) > 0 {
			content = append(toolResults, content...)
		}
		result.Messages = append(result.Messages, anthropicMessage{
			Role:    currentRole,
			Content: content,
		})
		content, toolResults = nil, nil
	}

	for entryIndex, entry := range entries {
		entryRole, blocks := provider.DialogueOf(entry)
		if entryRole == "" || len(blocks) == 0 {
			continue
		}
		for blockIndex, block := range blocks {
			encoded, keep, err := encodeBlock(entryRole, block, target, ids, deferred, result.Referenced)
			if err != nil {
				return anthropicContext{}, fmt.Errorf(
					"anthropic context entry %d block %d: %w",
					entryIndex,
					blockIndex,
					err,
				)
			}
			if !keep {
				continue
			}
			if encoded.role != currentRole {
				flushMessage()
				currentRole = encoded.role
			}
			if encoded.toolResult {
				toolResults = append(toolResults, encoded.raw)
			} else {
				content = append(content, encoded.raw)
			}
		}
	}
	flushMessage()
	return result, nil
}

func encodeBlock(
	entryRole core.MessageRole,
	block core.ContentBlock,
	target core.ModelConfig,
	ids map[string]string,
	deferred, referenced map[string]bool,
) (encodedBlock, bool, error) {
	var messageRole string
	switch entryRole {
	case core.MessageRoleUser:
		messageRole = roleUser
	case core.MessageRoleAssistant:
		messageRole = roleAssistant
	case core.MessageRoleTool:
		if block.Kind != core.ContentBlockToolResult {
			return encodedBlock{}, false, errors.New("anthropic tool role requires tool results")
		}
		messageRole = roleUser
	default:
		return encodedBlock{}, false, errors.New("anthropic unsupported message role")
	}

	var (
		content    any
		raw        json.RawMessage
		toolResult bool
	)
	switch block.Kind {
	case core.ContentBlockThinking:
		return encodedBlock{}, false, nil
	case core.ContentBlockText:
		content = requestTextBlock{
			Type: blockTypeText,
			Text: block.Text,
		}
	case core.ContentBlockToolCall:
		if entryRole != core.MessageRoleAssistant {
			return encodedBlock{}, false, errors.New("anthropic tool_use requires assistant role")
		}
		content = requestToolUseBlock{
			Type:  blockTypeToolUse,
			ID:    ids[block.CallID],
			Name:  block.Name,
			Input: json.RawMessage(block.Input),
		}
	case core.ContentBlockToolResult:
		messageRole = roleUser
		toolResult = true
		result := requestToolResultBlock{
			Type:      blockTypeToolResult,
			ToolUseID: ids[block.CallID],
			Content:   block.Text,
			IsError:   block.Error != nil,
		}
		if block.Error == nil && len(block.LoadedTools) > 0 {
			refs := make([]requestToolReferenceBlock, 0, len(block.LoadedTools))
			for _, name := range block.LoadedTools {
				if deferred[name] {
					refs = append(refs, requestToolReferenceBlock{
						Type:     blockTypeToolReference,
						ToolName: name,
					})
					referenced[name] = true
				}
			}
			if len(refs) > 0 {
				result.Content = refs
			}
		}
		content = result
	case core.ContentBlockReasoningState:
		if !provider.CanReplayReasoningState(target, block.State) {
			return encodedBlock{}, false, nil
		}
		raw = block.State.Payload
		// 已持久化原始载荷不由编码器构造，保留用户消息原有 tool_result 排序检查。
		if messageRole == roleUser && raw != nil {
			var header blockHeader
			if err := json.Unmarshal(raw, &header); err != nil {
				return encodedBlock{}, false, err
			}
			toolResult = header.Type == blockTypeToolResult
		}
	default:
		return encodedBlock{}, false, fmt.Errorf("unsupported block kind %q", block.Kind)
	}

	if raw == nil {
		var err error
		raw, err = json.Marshal(content)
		if err != nil {
			return encodedBlock{}, false, err
		}
	}
	return encodedBlock{
		role:       messageRole,
		raw:        raw,
		toolResult: toolResult,
	}, true, nil
}

func sensitiveStateValues(entries []core.HistoryEntry) []string {
	var values []string
	for _, entry := range entries {
		_, blocks := provider.DialogueOf(entry)
		for _, block := range blocks {
			if block.Kind != core.ContentBlockReasoningState || block.State == nil {
				continue
			}
			var content struct {
				Signature string `json:"signature"`
				Data      string `json:"data"`
			}
			if json.Unmarshal(block.State.Payload, &content) == nil {
				values = append(values, content.Signature, content.Data)
			}
		}
	}
	return values
}
