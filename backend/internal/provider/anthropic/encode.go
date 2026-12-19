package anthropicmessages

import (
	"encoding/json"
	"fmt"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"praxis/core"
	"praxis/internal/provider"
)

const (
	reasoningLevelOff    = "off"
	thinkingModeAdaptive = "adaptive"
	thinkingModeEnabled  = "enabled"
	minThinkingBudget    = 1024
)

type encodedContext struct {
	messages   []anthropic.MessageParam
	referenced map[string]bool
}

type encodedBlock struct {
	role       core.MessageRole
	block      anthropic.ContentBlockParamUnion
	toolResult bool
}

// buildParams 共享非流式与流式请求编码，构造官方 SDK MessageNewParams。
func buildParams(request provider.Request) (anthropic.MessageNewParams, bool, error) {
	deferredNames := make(map[string]bool, len(request.DeferredTools))
	for _, tool := range request.DeferredTools {
		deferredNames[tool.Name] = true
	}
	ctxData := encodeMessages(request.Messages, request.Model, deferredNames)

	params := anthropic.MessageNewParams{
		Model:    anthropic.Model(request.Model.ModelID),
		Messages: ctxData.messages,
		System: []anthropic.TextBlockParam{
			{Text: request.SystemPrompt},
		},
		MaxTokens: int64(request.Model.MaxOutputTokens),
		// 自动缓存随对话增长推进断点，复用工具定义与系统提示词前缀。
		CacheControl: anthropic.NewCacheControlEphemeralParam(),
	}

	// 推理等级已在配置边界校验并固定；enabled 思考预算由协议层按上下文 10% 推算并钳位至 [1024, maxOutputTokens/2]。
	if reasoning := request.Model.ReasoningLevel; reasoning == reasoningLevelOff {
		disabled := anthropic.NewThinkingConfigDisabledParam()
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfDisabled: &disabled}
	} else {
		switch request.Model.Thinking.Mode {
		case thinkingModeAdaptive:
			params.Thinking = anthropic.ThinkingConfigParamUnion{
				OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{},
			}
		case thinkingModeEnabled:
			params.Thinking = anthropic.ThinkingConfigParamOfEnabled(int64(deriveThinkingBudget(request.Model)))
		}
		if reasoning != "" {
			params.OutputConfig.Effort = anthropic.OutputConfigEffort(reasoning)
		}
	}

	if schema := request.OutputSchema; schema != nil {
		schemaObj, err := provider.DecodeSchemaObject(schema.Schema)
		if err != nil {
			return anthropic.MessageNewParams{}, false, fmt.Errorf("encode anthropic output schema: %w", err)
		}
		// 格式与 effort 共用 output_config，仅填充 Format 字段以保留已设置的推理强度。
		params.OutputConfig.Format = anthropic.JSONOutputFormatParam{
			Schema: schemaObj,
		}
	}

	totalTools := len(request.Tools) + len(request.DeferredTools)
	if totalTools > 0 {
		params.Tools = make([]anthropic.ToolUnionParam, 0, totalTools)
	}
	for _, tool := range request.Tools {
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{
			OfTool: &anthropic.ToolParam{
				Name:        tool.Name,
				Description: anthropic.String(tool.Description),
				InputSchema: param.Override[anthropic.ToolInputSchemaParam](json.RawMessage(tool.InputSchema)),
			},
		})
	}
	loadedNames := make(map[string]bool, len(request.LoadedTools))
	for _, name := range request.LoadedTools {
		loadedNames[name] = true
	}
	// 历史中仍有 tool_reference 的工具顶层保留 defer_loading，无引用的已加载工具直接发送常规定义。
	for _, tool := range request.DeferredTools {
		toolParam := &anthropic.ToolParam{
			Name:        tool.Name,
			Description: anthropic.String(tool.Description),
			InputSchema: param.Override[anthropic.ToolInputSchemaParam](json.RawMessage(tool.InputSchema)),
		}
		if !loadedNames[tool.Name] || ctxData.referenced[tool.Name] {
			toolParam.DeferLoading = anthropic.Bool(true)
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: toolParam})
	}

	return params, len(params.Tools) > 0, nil
}

// encodeMessages 将历史块平铺编码并按相邻同角色合并消息；合并后的 user 消息里 tool_result 排在用户文本前。
func encodeMessages(
	entries []core.HistoryEntry,
	target core.ModelConfig,
	deferred map[string]bool,
) encodedContext {
	result := encodedContext{
		referenced: make(map[string]bool),
	}
	ids := provider.NormalizeToolCallIDs(entries)

	var (
		currentRole core.MessageRole
		content     []anthropic.ContentBlockParamUnion
		toolResults []anthropic.ContentBlockParamUnion
	)
	flushMessage := func() {
		if currentRole == "" {
			return
		}
		if len(toolResults) > 0 {
			content = append(toolResults, content...)
		}
		if currentRole == core.MessageRoleAssistant {
			result.messages = append(result.messages, anthropic.NewAssistantMessage(content...))
		} else {
			result.messages = append(result.messages, anthropic.NewUserMessage(content...))
		}
		content, toolResults = nil, nil
	}

	for _, entry := range entries {
		entryRole, blocks := provider.DialogueOf(entry)
		for _, block := range blocks {
			encoded, keep := encodeBlock(entryRole, block, target, ids, deferred, result.referenced)
			if !keep {
				continue
			}
			if encoded.role != currentRole {
				flushMessage()
				currentRole = encoded.role
			}
			if encoded.toolResult {
				toolResults = append(toolResults, encoded.block)
			} else {
				content = append(content, encoded.block)
			}
		}
	}
	flushMessage()
	return result
}

func encodeBlock(
	entryRole core.MessageRole,
	block core.ContentBlock,
	target core.ModelConfig,
	ids map[string]string,
	deferred, referenced map[string]bool,
) (encodedBlock, bool) {
	role := core.MessageRoleUser
	if entryRole == core.MessageRoleAssistant {
		role = core.MessageRoleAssistant
	}

	switch block.Kind {
	case core.ContentBlockThinking:
		return encodedBlock{}, false

	case core.ContentBlockText:
		return encodedBlock{
			role:  role,
			block: anthropic.NewTextBlock(block.Text),
		}, true

	case core.ContentBlockToolCall:
		input := json.RawMessage(block.Input)
		var object map[string]json.RawMessage
		if json.Unmarshal(input, &object) != nil || object == nil {
			// 历史失败工具调用的参数原文可能为空或非 JSON 对象，重放时回退为空对象以满足 Anthropic 协议。
			input = json.RawMessage("{}")
		}
		return encodedBlock{
			role:  role,
			block: anthropic.NewToolUseBlock(ids[block.CallID], input, block.Name),
		}, true

	case core.ContentBlockToolResult:
		toolResult := anthropic.ToolResultBlockParam{
			ToolUseID: ids[block.CallID],
		}
		if block.Error != nil {
			toolResult.IsError = anthropic.Bool(true)
		}
		if block.Error == nil && len(block.LoadedTools) > 0 {
			refs := make([]anthropic.ToolResultBlockParamContentUnion, 0, len(block.LoadedTools))
			for _, name := range block.LoadedTools {
				if deferred[name] {
					refs = append(refs, anthropic.ToolResultBlockParamContentUnion{
						OfToolReference: &anthropic.ToolReferenceBlockParam{
							ToolName: name,
						},
					})
					referenced[name] = true
				}
			}
			if len(refs) > 0 {
				toolResult.Content = refs
			}
		}
		if len(toolResult.Content) == 0 {
			toolResult.Content = []anthropic.ToolResultBlockParamContentUnion{
				{OfText: &anthropic.TextBlockParam{Text: block.Text}},
			}
		}
		return encodedBlock{
			role:       core.MessageRoleUser,
			block:      anthropic.ContentBlockParamUnion{OfToolResult: &toolResult},
			toolResult: true,
		}, true

	case core.ContentBlockReasoningState:
		if !provider.CanReplayReasoningState(target, block.State) {
			return encodedBlock{}, false
		}
		return encodedBlock{
			role:  role,
			block: param.Override[anthropic.ContentBlockParamUnion](block.State.Payload),
		}, true

	default:
		return encodedBlock{}, false
	}
}

// deriveThinkingBudget 按上下文窗口的 10% 自动推算 Anthropic enabled 思考预算，并钳位至 [1024, MaxOutputTokens/2]。
// 配置边界已保证 enabled 模式满足 MaxOutputTokens > 1024，结果恒满足 1024 <= budget < MaxOutputTokens。
func deriveThinkingBudget(model core.ModelConfig) int {
	return max(minThinkingBudget, min(model.ContextWindow/10, model.MaxOutputTokens/2))
}
