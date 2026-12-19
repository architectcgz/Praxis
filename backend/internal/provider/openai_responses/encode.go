package openairesponses

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

const reasoningLevelOff = "off"

type requestFlags struct {
	allowTools      bool
	allowToolSearch bool
}

// buildParams 共享非流式与流式请求编码，构造官方 SDK ResponseNewParams。
func buildParams(request provider.Request) (responses.ResponseNewParams, requestFlags, error) {
	deferredByName := make(map[string]tools.ToolDefinition, len(request.DeferredTools))
	for _, tool := range request.DeferredTools {
		deferredByName[tool.Name] = tool
	}
	input, delivered, err := encodeMessages(request.SystemPrompt, request.Messages, request.Model, deferredByName)
	if err != nil {
		return responses.ResponseNewParams{}, requestFlags{}, err
	}

	params := responses.ResponseNewParams{
		Model:           shared.ResponsesModel(request.Model.ModelID),
		Store:           openai.Bool(false),
		MaxOutputTokens: openai.Int(int64(request.Model.MaxOutputTokens)),
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: input,
		},
	}
	if request.PromptCacheKey != "" {
		// 同一会话的多轮请求共用路由 key，不随单次 Run 或请求变化。
		params.PromptCacheKey = openai.String(request.PromptCacheKey)
	}
	if reasoning := request.Model.ReasoningLevel; reasoning != "" && reasoning != reasoningLevelOff {
		params.Reasoning = shared.ReasoningParam{
			Effort:  shared.ReasoningEffort(reasoning),
			Summary: shared.ReasoningSummaryAuto,
		}
		params.Include = []responses.ResponseIncludable{
			responses.ResponseIncludableReasoningEncryptedContent,
		}
	}
	if schema := request.OutputSchema; schema != nil {
		schemaObj, err := provider.DecodeSchemaObject(schema.Schema)
		if err != nil {
			return responses.ResponseNewParams{}, requestFlags{}, fmt.Errorf("encode responses output schema: %w", err)
		}
		params.Text = responses.ResponseTextConfigParam{
			Format: responses.ResponseFormatTextConfigUnionParam{
				OfJSONSchema: &responses.ResponseFormatTextJSONSchemaConfigParam{
					Name:   schema.Name,
					Schema: schemaObj,
					Strict: openai.Bool(true),
				},
			},
		}
	}

	allowToolSearch := false
	if len(request.Tools) > 0 {
		params.Tools = make([]responses.ToolUnionParam, 0, len(request.Tools))
		for _, tool := range request.Tools {
			schemaObj, err := provider.DecodeSchemaObject(tool.InputSchema)
			if err != nil {
				return responses.ResponseNewParams{}, requestFlags{}, fmt.Errorf(
					"encode responses tool %q schema: %w",
					tool.Name,
					err,
				)
			}
			if len(request.DeferredTools) > 0 && tool.Name == tools.ToolNameLoadTools {
				allowToolSearch = true
				params.Tools = append(params.Tools, responses.ToolUnionParam{
					OfToolSearch: &responses.ToolSearchToolParam{
						Execution:   responses.ToolSearchToolExecutionClient,
						Description: openai.String(tool.Description),
						Parameters:  schemaObj,
					},
				})
				continue
			}
			params.Tools = append(params.Tools, responses.ToolUnionParam{
				OfFunction: &responses.FunctionToolParam{
					Name:        tool.Name,
					Description: openai.String(tool.Description),
					Parameters:  schemaObj,
					Strict:      openai.Bool(false),
				},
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
		schemaObj, err := provider.DecodeSchemaObject(tool.InputSchema)
		if err != nil {
			return responses.ResponseNewParams{}, requestFlags{}, fmt.Errorf(
				"encode responses tool %q schema: %w",
				tool.Name,
				err,
			)
		}
		params.Tools = append(params.Tools, responses.ToolUnionParam{
			OfFunction: &responses.FunctionToolParam{
				Name:        tool.Name,
				Description: openai.String(tool.Description),
				Parameters:  schemaObj,
				Strict:      openai.Bool(false),
			},
		})
	}

	return params, requestFlags{
		allowTools:      len(params.Tools) > 0 || len(delivered) > 0,
		allowToolSearch: allowToolSearch,
	}, nil
}

// encodeMessages 按原始顺序编码 input items，仅重放与目标模型身份完全一致的推理状态。
func encodeMessages(
	systemPrompt string,
	entries []core.HistoryEntry,
	target core.ModelConfig,
	deferredByName map[string]tools.ToolDefinition,
) (responses.ResponseInputParam, map[string]bool, error) {
	input := responses.ResponseInputParam{
		{
			OfMessage: &responses.EasyInputMessageParam{
				Type: responses.EasyInputMessageTypeMessage,
				Role: responses.EasyInputMessageRoleSystem,
				Content: responses.EasyInputMessageContentUnionParam{
					OfInputItemContentList: responses.ResponseInputMessageContentListParam{
						responses.ResponseInputContentParamOfInputText(systemPrompt),
					},
				},
			},
		},
	}
	delivered := make(map[string]bool)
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
) ([]responses.ResponseInputItemUnionParam, error) {
	entryRole, blocks := provider.DialogueOf(entry)
	if entryRole == "" || len(blocks) == 0 {
		return nil, nil
	}

	var (
		items            []responses.ResponseInputItemUnionParam
		pendingReasoning []responses.ResponseInputItemUnionParam
		text             strings.Builder
	)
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
		if entryRole == core.MessageRoleAssistant {
			// 历史 assistant 文本以 EasyInputMessage 纯字符串形式回放，绝不向 assistant 角色发送 input_text。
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

	for blockIndex, block := range blocks {
		switch block.Kind {
		case core.ContentBlockThinking:
			continue
		case core.ContentBlockText:
			text.WriteString(block.Text)
			continue
		case core.ContentBlockReasoningState:
			flushText()
			if !provider.CanReplayReasoningState(target, block.State) {
				continue
			}
			// 暂存推理状态，仅当同一条目中随后存在可编码输出项时才随其输出，避免尾部孤立 reasoning 触发上游 400。
			pendingReasoning = append(
				pendingReasoning,
				param.Override[responses.ResponseInputItemUnionParam](block.State.Payload),
			)
			continue
		}

		flushText()
		item, keep, err := encodeToolBlock(block, ids, deferredByName, delivered)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", blockIndex, err)
		}
		if keep {
			flushPendingReasoning()
			items = append(items, item)
		}
	}
	flushText()
	return items, nil
}

func encodeToolBlock(
	block core.ContentBlock,
	ids map[string]string,
	deferredByName map[string]tools.ToolDefinition,
	delivered map[string]bool,
) (responses.ResponseInputItemUnionParam, bool, error) {
	switch block.Kind {
	case core.ContentBlockToolCall:
		if len(deferredByName) > 0 && block.Name == tools.ToolNameLoadTools {
			args, err := compactJSONObject(json.RawMessage(block.Input))
			if err != nil {
				// 失败调用的参数原文可能不是对象，搜索调用重放仍须满足协议结构。
				args = "{}"
			}
			return responses.ResponseInputItemUnionParam{
				OfToolSearchCall: &responses.ResponseInputItemToolSearchCallParam{
					Execution: string(responses.ToolSearchToolExecutionClient),
					CallID:    openai.String(ids[block.CallID]),
					Arguments: json.RawMessage(args),
				},
			}, true, nil
		}
		return responses.ResponseInputItemParamOfFunctionCall(block.Input, ids[block.CallID], block.Name), true, nil

	case core.ContentBlockToolResult:
		if len(deferredByName) > 0 && block.Name == tools.ToolNameLoadTools {
			resolved := make([]responses.ResponseToolSearchOutputItemParamToolUnion, 0, len(block.LoadedTools))
			if block.Error == nil {
				for _, name := range block.LoadedTools {
					tool, ok := deferredByName[name]
					if !ok {
						continue
					}
					schemaObj, err := provider.DecodeSchemaObject(tool.InputSchema)
					if err != nil {
						return responses.ResponseInputItemUnionParam{}, false, fmt.Errorf(
							"encode tool_search_output %q schema: %w",
							tool.Name,
							err,
						)
					}
					resolved = append(resolved, responses.ResponseToolSearchOutputItemParamToolUnion{
						OfFunction: &responses.FunctionToolParam{
							Name:         tool.Name,
							Description:  openai.String(tool.Description),
							Parameters:   schemaObj,
							Strict:       openai.Bool(false),
							DeferLoading: openai.Bool(true),
						},
					})
					delivered[name] = true
				}
			}
			return responses.ResponseInputItemUnionParam{
				OfToolSearchOutput: &responses.ResponseToolSearchOutputItemParam{
					Execution: responses.ResponseToolSearchOutputItemParamExecutionClient,
					CallID:    openai.String(ids[block.CallID]),
					Status:    responses.ResponseToolSearchOutputItemParamStatusCompleted,
					Tools:     resolved,
				},
			}, true, nil
		}
		return responses.ResponseInputItemUnionParam{
			OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
				CallID: openai.String(ids[block.CallID]),
				Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{
					OfString: openai.String(block.Text),
				},
			},
		}, true, nil

	default:
		return responses.ResponseInputItemUnionParam{}, false, nil
	}
}

func compactJSONObject(raw json.RawMessage) (string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", fmt.Errorf("responses tool search arguments must be a JSON object: %w", err)
	}
	if object == nil {
		return "", errors.New("responses tool search arguments must be a JSON object")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", err
	}
	return compact.String(), nil
}
