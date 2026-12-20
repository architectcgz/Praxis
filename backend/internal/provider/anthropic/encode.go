package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"praxis/core"
	"praxis/internal/provider"
)

const (
	reasoningLevelOff    = "off"
	thinkingModeAdaptive = "adaptive"
	thinkingModeEnabled  = "enabled"
	thinkingModeDisabled = "disabled"
	thinkingModeOmit     = "omit"
	structuredPromptJSON = "prompt_json"
	minThinkingBudget    = 1024
)

type encodedBlock struct {
	role       core.MessageRole
	block      sdk.ContentBlockParamUnion
	toolResult bool
}

// buildParams 共享非流式与流式请求编码，依据 ModelCapabilities 控制缓存、思考与结构化输出特性。
func buildParams(req provider.Request) sdk.MessageNewParams {
	caps := req.Model.Capabilities
	systemPrompt := req.SystemPrompt
	if req.OutputSchema != nil && strings.EqualFold(caps.StructuredOutput, structuredPromptJSON) {
		guidance := fmt.Sprintf(
			"Respond with a single valid JSON object matching schema %q:\n%s",
			req.OutputSchema.Name,
			string(req.OutputSchema.Schema),
		)
		if systemPrompt == "" {
			systemPrompt = guidance
		} else {
			systemPrompt = systemPrompt + "\n\n" + guidance
		}
	}

	params := sdk.MessageNewParams{
		Model:     sdk.Model(req.Model.ModelID),
		Messages:  encodeMessages(req.Messages, req.Model),
		MaxTokens: int64(req.Model.MaxOutputTokens),
	}
	if systemPrompt != "" {
		params.System = []sdk.TextBlockParam{
			{Text: systemPrompt},
		}
	}
	if caps.PromptCacheEnabled() {
		params.CacheControl = sdk.NewCacheControlEphemeralParam()
	}

	applyThinking(&params, req.Model)

	if schema := req.OutputSchema; schema != nil && !strings.EqualFold(caps.StructuredOutput, structuredPromptJSON) {
		schemaObj := schema.SchemaObject
		if schemaObj == nil {
			schemaObj = provider.DecodeSchemaObject(schema.Schema)
		}
		params.OutputConfig.Format = sdk.JSONOutputFormatParam{
			Schema: schemaObj,
		}
	}

	if len(req.Tools) > 0 {
		params.Tools = make([]sdk.ToolUnionParam, 0, len(req.Tools))
		for _, tool := range req.Tools {
			rawSchema := tool.InputSchema
			if len(rawSchema) == 0 {
				rawSchema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			params.Tools = append(params.Tools, sdk.ToolUnionParam{
				OfTool: &sdk.ToolParam{
					Name:        tool.Name,
					Description: sdk.String(tool.Description),
					InputSchema: param.Override[sdk.ToolInputSchemaParam](rawSchema),
				},
			})
		}
	}

	return params
}

func applyThinking(params *sdk.MessageNewParams, model core.ModelSpec) {
	mode := strings.ToLower(strings.TrimSpace(model.Capabilities.ThinkingMode))
	if mode == thinkingModeOmit {
		return
	}
	reasoning := strings.TrimSpace(model.ReasoningLevel)
	if reasoning == reasoningLevelOff {
		if mode != "" {
			disabled := sdk.NewThinkingConfigDisabledParam()
			params.Thinking = sdk.ThinkingConfigParamUnion{OfDisabled: &disabled}
		}
		return
	}
	switch mode {
	case thinkingModeAdaptive:
		params.Thinking = sdk.ThinkingConfigParamUnion{
			OfAdaptive: &sdk.ThinkingConfigAdaptiveParam{},
		}
	case thinkingModeEnabled:
		if model.MaxOutputTokens > minThinkingBudget {
			budget := deriveThinkingBudget(model.ContextWindow, model.MaxOutputTokens)
			params.Thinking = sdk.ThinkingConfigParamOfEnabled(int64(budget))
		}
	case thinkingModeDisabled:
		disabled := sdk.NewThinkingConfigDisabledParam()
		params.Thinking = sdk.ThinkingConfigParamUnion{OfDisabled: &disabled}
	}
	if reasoning != "" && mode != thinkingModeDisabled {
		params.OutputConfig.Effort = sdk.OutputConfigEffort(reasoning)
	}
}

func encodeMessages(entries []provider.Message, target core.ModelSpec) []sdk.MessageParam {
	ids := provider.NormalizeToolCallIDs(entries)
	var (
		messages    []sdk.MessageParam
		currentRole core.MessageRole
		content     []sdk.ContentBlockParamUnion
		toolResults []sdk.ContentBlockParamUnion
	)
	flush := func() {
		if currentRole == "" || (len(content) == 0 && len(toolResults) == 0) {
			content, toolResults = nil, nil
			return
		}
		if len(toolResults) > 0 {
			content = append(toolResults, content...)
		}
		if currentRole == core.RoleAssistant {
			messages = append(messages, sdk.NewAssistantMessage(content...))
		} else {
			messages = append(messages, sdk.NewUserMessage(content...))
		}
		content, toolResults = nil, nil
	}
	appendBlock := func(item encodedBlock) {
		if item.role != currentRole {
			flush()
			currentRole = item.role
		}
		if item.toolResult {
			toolResults = append(toolResults, item.block)
		} else {
			content = append(content, item.block)
		}
	}

	for _, entry := range entries {
		if entry.Role == core.RoleAssistant && provider.CanReplayReasoningState(target, entry.ReasoningState) {
			for _, raw := range unpackReasoningPayloads(entry.ReasoningState.Payload) {
				appendBlock(encodedBlock{
					role:  core.RoleAssistant,
					block: param.Override[sdk.ContentBlockParamUnion](raw),
				})
			}
		}
		for _, block := range entry.Blocks {
			encoded, keep := encodeBlock(entry.Role, block, ids)
			if !keep {
				continue
			}
			appendBlock(encoded)
		}
	}
	flush()
	return messages
}

func encodeBlock(
	entryRole core.MessageRole,
	block core.ContentBlock,
	ids map[string]string,
) (encodedBlock, bool) {
	role := core.RoleUser
	if entryRole == core.RoleAssistant {
		role = core.RoleAssistant
	}

	switch block.Kind {
	case core.BlockThinking:
		return encodedBlock{}, false

	case core.BlockText:
		if block.Text == "" {
			return encodedBlock{}, false
		}
		return encodedBlock{
			role:  role,
			block: sdk.NewTextBlock(block.Text),
		}, true

	case core.BlockToolCall:
		input := block.ToolInput
		var obj map[string]json.RawMessage
		if json.Unmarshal(input, &obj) != nil || obj == nil {
			input = json.RawMessage("{}")
		}
		return encodedBlock{
			role:  role,
			block: sdk.NewToolUseBlock(ids[block.ToolCallID], input, block.ToolName),
		}, true

	case core.BlockToolResult:
		toolResult := sdk.ToolResultBlockParam{
			ToolUseID: ids[block.ToolCallID],
			Content: []sdk.ToolResultBlockParamContentUnion{
				{OfText: &sdk.TextBlockParam{Text: block.Text}},
			},
		}
		if !block.ToolOK || block.ToolError != "" {
			toolResult.IsError = sdk.Bool(true)
		}
		return encodedBlock{
			role:       core.RoleUser,
			block:      sdk.ContentBlockParamUnion{OfToolResult: &toolResult},
			toolResult: true,
		}, true

	default:
		return encodedBlock{}, false
	}
}

func unpackReasoningPayloads(payload json.RawMessage) []json.RawMessage {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err == nil {
			return items
		}
	}
	return []json.RawMessage{trimmed}
}

func packReasoningPayloads(items []json.RawMessage) json.RawMessage {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		return bytes.Clone(items[0])
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return bytes.Clone(items[0])
	}
	return encoded
}

func deriveThinkingBudget(contextWindow, maxOutputTokens int) int {
	upper := max(minThinkingBudget, maxOutputTokens/2)
	if upper >= maxOutputTokens {
		upper = maxOutputTokens - 1
	}
	return max(minThinkingBudget, min(contextWindow/10, upper))
}
