package openairesponses

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"

	"praxis/core"
	"praxis/internal/provider"
)

const reasoningLevelOff = "off"

// buildParams 共享非流式与流式请求编码，使用扁平工具定义与按能力开关控制的扩展参数。
func buildParams(req provider.Request) (responses.ResponseNewParams, bool) {
	caps := req.Model.Capabilities
	params := responses.ResponseNewParams{
		Model:           shared.ResponsesModel(req.Model.ModelID),
		Store:           openai.Bool(false),
		MaxOutputTokens: openai.Int(int64(req.Model.MaxOutputTokens)),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: encodeMessages(req.SystemPrompt, req.Messages, req.Model),
		},
	}
	if req.PromptCacheKey != "" && caps.PromptCacheEnabled(true) {
		params.PromptCacheKey = openai.String(req.PromptCacheKey)
	}
	if reasoning := strings.TrimSpace(req.Model.ReasoningLevel); reasoning != "" && reasoning != reasoningLevelOff {
		params.Reasoning = shared.ReasoningParam{
			Effort:  shared.ReasoningEffort(reasoning),
			Summary: shared.ReasoningSummaryAuto,
		}
		params.Include = []responses.ResponseIncludable{
			responses.ResponseIncludableReasoningEncryptedContent,
		}
	}
	if schema := req.OutputSchema; schema != nil {
		schemaObj := schema.SchemaObject
		if schemaObj == nil {
			schemaObj = provider.DecodeSchemaObject(schema.Schema)
		}
		params.Text = responses.ResponseTextConfigParam{
			Format: responses.ResponseFormatTextConfigUnionParam{
				OfJSONSchema: &responses.ResponseFormatTextJSONSchemaConfigParam{
					Name:   schema.Name,
					Schema: schemaObj,
					Strict: openai.Bool(caps.StrictSchemaEnabled(true)),
				},
			},
		}
	}

	strictTools := caps.StrictSchemaEnabled(false)
	if len(req.Tools) > 0 {
		params.Tools = make([]responses.ToolUnionParam, 0, len(req.Tools))
		for _, tool := range req.Tools {
			params.Tools = append(params.Tools, responses.ToolUnionParam{
				OfFunction: &responses.FunctionToolParam{
					Name:        tool.Name,
					Description: openai.String(tool.Description),
					Parameters:  provider.DecodeSchemaObject(tool.InputSchema),
					Strict:      openai.Bool(strictTools),
				},
			})
		}
	}

	return params, len(params.Tools) > 0
}

func encodeMessages(
	systemPrompt string,
	entries []provider.Message,
	target core.ModelSpec,
) responses.ResponseInputParam {
	input := make(responses.ResponseInputParam, 0, len(entries)+1)
	if systemPrompt != "" {
		input = append(input, responses.ResponseInputItemUnionParam{
			OfMessage: &responses.EasyInputMessageParam{
				Type: responses.EasyInputMessageTypeMessage,
				Role: responses.EasyInputMessageRoleSystem,
				Content: responses.EasyInputMessageContentUnionParam{
					OfInputItemContentList: responses.ResponseInputMessageContentListParam{
						responses.ResponseInputContentParamOfInputText(systemPrompt),
					},
				},
			},
		})
	}
	ids := provider.NormalizeToolCallIDs(entries)
	for _, entry := range entries {
		input = append(input, encodeEntryItems(entry, target, ids)...)
	}
	return input
}

func encodeEntryItems(
	entry provider.Message,
	target core.ModelSpec,
	ids map[string]string,
) []responses.ResponseInputItemUnionParam {
	if entry.Role == "" || len(entry.Blocks) == 0 {
		return nil
	}

	var (
		items            []responses.ResponseInputItemUnionParam
		pendingReasoning []responses.ResponseInputItemUnionParam
		text             strings.Builder
	)
	if entry.Role == core.RoleAssistant && provider.CanReplayReasoningState(target, entry.ReasoningState) {
		for _, raw := range unpackReasoningPayloads(entry.ReasoningState.Payload) {
			pendingReasoning = append(
				pendingReasoning,
				param.Override[responses.ResponseInputItemUnionParam](raw),
			)
		}
	}

	flushPendingReasoning := func() {
		if len(pendingReasoning) > 0 {
			items = append(items, pendingReasoning...)
			pendingReasoning = nil
		}
	}
	flushText := func() {
		if text.Len() == 0 {
			return
		}
		flushPendingReasoning()
		if entry.Role == core.RoleAssistant {
			items = append(items, responses.ResponseInputItemUnionParam{
				OfMessage: &responses.EasyInputMessageParam{
					Type: responses.EasyInputMessageTypeMessage,
					Role: responses.EasyInputMessageRoleAssistant,
					Content: responses.EasyInputMessageContentUnionParam{
						OfString: openai.String(text.String()),
					},
				},
			})
		} else {
			items = append(items, responses.ResponseInputItemUnionParam{
				OfMessage: &responses.EasyInputMessageParam{
					Type: responses.EasyInputMessageTypeMessage,
					Role: responses.EasyInputMessageRoleUser,
					Content: responses.EasyInputMessageContentUnionParam{
						OfInputItemContentList: responses.ResponseInputMessageContentListParam{
							responses.ResponseInputContentParamOfInputText(text.String()),
						},
					},
				},
			})
		}
		text.Reset()
	}

	for _, block := range entry.Blocks {
		switch block.Kind {
		case core.BlockThinking:
			continue
		case core.BlockText:
			text.WriteString(block.Text)
		case core.BlockToolCall:
			flushText()
			flushPendingReasoning()
			items = append(
				items,
				responses.ResponseInputItemParamOfFunctionCall(
					string(block.ToolInput),
					ids[block.ToolCallID],
					block.ToolName,
				),
			)
		case core.BlockToolResult:
			flushText()
			items = append(items, responses.ResponseInputItemUnionParam{
				OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
					CallID: openai.String(ids[block.ToolCallID]),
					Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{
						OfString: openai.String(block.Text),
					},
				},
			})
		}
	}
	flushText()
	return items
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
