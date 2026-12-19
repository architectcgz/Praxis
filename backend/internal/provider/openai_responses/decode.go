package openairesponses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v4/packages/ssestream"
	"github.com/openai/openai-go/v4/responses"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/openaisdk"
	"praxis/internal/provider/streaming"
	"praxis/internal/tools"
)

const (
	partOutputText    = "output_text"
	partRefusal       = "refusal"
	partSummaryText   = "summary_text"
	partReasoningText = "reasoning_text"
)

type partKey struct {
	outputIndex int
	kind        string
	partIndex   int
}

// decodeResponse 解码非流式 Responses 响应并校验 B4 契约与工具声明边界；
// 失败终态保留已上报合法用量并返回 ProviderError，其余协议违背返回 ContractError。
func decodeResponse(
	resp *responses.Response,
	target core.ModelConfig,
	flags requestFlags,
) (provider.Response, error) {
	if resp == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("responses returned empty response"))
	}
	if resp.Status == responses.ResponseStatusFailed {
		return provider.Response{Usage: decodeUsage(resp.Usage)}, upstreamError(
			string(resp.Error.Code),
			resp.Error.Message,
		)
	}
	decoded, err := decodeSnapshot(resp, decodeUsage(resp.Usage), target, flags)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	return decoded, nil
}

func decodeSnapshot(
	resp *responses.Response,
	usage core.Usage,
	target core.ModelConfig,
	flags requestFlags,
) (provider.Response, error) {
	if resp.Status != responses.ResponseStatusCompleted && resp.Status != responses.ResponseStatusIncomplete {
		return provider.Response{}, fmt.Errorf("responses unexpected synchronous status %q", resp.Status)
	}

	completed := resp.Status == responses.ResponseStatusCompleted
	refused, toolSearchArgs, err := validateOutputItems(resp.Output, completed, flags, nil)
	if err != nil {
		return provider.Response{}, err
	}

	var (
		blocks    = make([]core.ContentBlock, 0)
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
	)
	emitTerminal := completed && !refused
	for index, output := range resp.Output {
		switch output.Type {
		case "message":
			msg := output.AsMessage()
			for _, part := range msg.Content {
				text := messagePartText(part)
				if text != "" {
					textBuf.WriteString(text)
					blocks = append(blocks, core.NewTextBlock(text))
				}
			}
		case "reasoning":
			reasoning := output.AsReasoning()
			for _, summary := range reasoning.Summary {
				if summary.Text != "" {
					blocks = append(blocks, core.NewThinkingBlock(summary.Text))
				}
			}
			for _, content := range reasoning.Content {
				if content.Text != "" {
					blocks = append(blocks, core.NewThinkingBlock(content.Text))
				}
			}
			if emitTerminal && reasoning.EncryptedContent != "" {
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolOpenAIResponses,
					ModelID:    target.ModelID,
					Payload:    json.RawMessage(output.RawJSON()),
				}))
			}
		case "function_call":
			if !emitTerminal {
				continue
			}
			call := output.AsFunctionCall()
			toolCalls = append(toolCalls, provider.ToolCall{
				ID:        call.CallID,
				Name:      call.Name,
				Arguments: call.Arguments,
			})
			blocks = append(blocks, core.NewToolCallBlock(call.CallID, call.Name, call.Arguments))
		case "tool_search_call":
			if !emitTerminal {
				continue
			}
			call := output.AsToolSearchCall()
			args := toolSearchArgs[index]
			toolCalls = append(toolCalls, provider.ToolCall{
				ID:        call.CallID,
				Name:      tools.ToolNameLoadTools,
				Arguments: args,
			})
			blocks = append(blocks, core.NewToolCallBlock(call.CallID, tools.ToolNameLoadTools, args))
		}
	}

	reason, err := resolveStopReason(resp, len(toolCalls) > 0, refused)
	if err != nil {
		return provider.Response{}, err
	}
	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: reason,
		Usage:      usage,
	}, nil
}

// decodeStream 逐事件消费官方 SDK SSE 流，实时推送文本与思考增量，并在终态快照到达后释放推理状态与工具调用。
func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[responses.ResponseStreamEventUnion],
	target core.ModelConfig,
	flags requestFlags,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	emitted := make(map[partKey]string)
	doneReasoningRaw := make(map[int]json.RawMessage)
	refused := false

	emitDelta := func(key partKey, delta string, kind provider.StreamEventKind) error {
		if delta == "" {
			return nil
		}
		outputIndex := key.outputIndex
		if err := emit(provider.StreamEvent{
			Kind:        kind,
			Text:        delta,
			OutputIndex: &outputIndex,
		}); err != nil {
			return err
		}
		emitted[key] += delta
		return nil
	}

	flushSuffix := func(key partKey, full string, kind provider.StreamEventKind) error {
		if full == "" {
			return nil
		}
		already := emitted[key]
		if full == already {
			return nil
		}
		if already == "" {
			return emitDelta(key, full, kind)
		}
		if strings.HasPrefix(full, already) {
			return emitDelta(key, full[len(already):], kind)
		}
		return nil
	}

	for stream.Next() {
		event := stream.Current()
		switch event.Type {
		case "error":
			return "", upstreamError(event.Code, event.Message)

		case "response.output_text.delta":
			key := partKey{
				outputIndex: int(event.OutputIndex),
				kind:        partOutputText,
				partIndex:   int(event.ContentIndex),
			}
			if err := emitDelta(key, event.Delta, provider.StreamTextDelta); err != nil {
				return "", err
			}

		case "response.refusal.delta":
			if event.Delta != "" {
				refused = true
			}
			key := partKey{
				outputIndex: int(event.OutputIndex),
				kind:        partRefusal,
				partIndex:   int(event.ContentIndex),
			}
			if err := emitDelta(key, event.Delta, provider.StreamTextDelta); err != nil {
				return "", err
			}

		case "response.reasoning_summary_text.delta":
			key := partKey{
				outputIndex: int(event.OutputIndex),
				kind:        partSummaryText,
				partIndex:   int(event.SummaryIndex),
			}
			if err := emitDelta(key, event.Delta, provider.StreamThinkingDelta); err != nil {
				return "", err
			}

		case "response.reasoning_text.delta":
			key := partKey{
				outputIndex: int(event.OutputIndex),
				kind:        partReasoningText,
				partIndex:   int(event.ContentIndex),
			}
			if err := emitDelta(key, event.Delta, provider.StreamThinkingDelta); err != nil {
				return "", err
			}

		case "response.output_item.done":
			if event.Item.Type == "reasoning" && event.Item.EncryptedContent != "" {
				doneReasoningRaw[int(event.OutputIndex)] = json.RawMessage(event.Item.RawJSON())
			}

		case "response.failed":
			resp := event.Response
			if usage := decodeUsage(resp.Usage); usage.Reported() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}
			return "", upstreamError(string(resp.Error.Code), resp.Error.Message)

		case "response.completed", "response.incomplete":
			resp := event.Response
			completed := event.Type == "response.completed"
			expectedStatus := responses.ResponseStatusCompleted
			if !completed {
				expectedStatus = responses.ResponseStatusIncomplete
			}
			if resp.Status != expectedStatus {
				return "", httpclient.ContractError(errors.New("responses inconsistent terminal status"))
			}

			// 补齐未在 delta 阶段发出的文本/思考后缀。
			for outputIndex, output := range resp.Output {
				switch output.Type {
				case "message":
					msg := output.AsMessage()
					for partIndex, part := range msg.Content {
						switch part.Type {
						case partOutputText:
							key := partKey{
								outputIndex: outputIndex,
								kind:        partOutputText,
								partIndex:   partIndex,
							}
							if err := flushSuffix(key, part.Text, provider.StreamTextDelta); err != nil {
								return "", err
							}
						case partRefusal:
							if part.Refusal != "" {
								refused = true
							}
							key := partKey{
								outputIndex: outputIndex,
								kind:        partRefusal,
								partIndex:   partIndex,
							}
							if err := flushSuffix(key, part.Refusal, provider.StreamTextDelta); err != nil {
								return "", err
							}
						}
					}
				case "reasoning":
					reasoning := output.AsReasoning()
					for summaryIndex, summary := range reasoning.Summary {
						key := partKey{
							outputIndex: outputIndex,
							kind:        partSummaryText,
							partIndex:   summaryIndex,
						}
						if err := flushSuffix(key, summary.Text, provider.StreamThinkingDelta); err != nil {
							return "", err
						}
					}
					for contentIndex, content := range reasoning.Content {
						key := partKey{
							outputIndex: outputIndex,
							kind:        partReasoningText,
							partIndex:   contentIndex,
						}
						if err := flushSuffix(key, content.Text, provider.StreamThinkingDelta); err != nil {
							return "", err
						}
					}
				}
			}

			if usage := decodeUsage(resp.Usage); usage.Reported() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

			snapshotRefused, toolSearchArgs, err := validateOutputItems(resp.Output, completed, flags, doneReasoningRaw)
			if err != nil {
				return "", httpclient.ContractError(err)
			}
			refused = refused || snapshotRefused

			if !completed {
				reason, err := resolveStopReason(&resp, false, refused)
				if err != nil {
					return "", httpclient.ContractError(err)
				}
				return reason, nil
			}
			if refused {
				return provider.StopRefused, nil
			}

			// 终态校验全部通过后再按 output 顺序释放推理续传密文与完整工具调用。
			toolCount := 0
			for outputIndex, output := range resp.Output {
				idx := outputIndex
				switch output.Type {
				case "reasoning":
					reasoning := output.AsReasoning()
					if reasoning.EncryptedContent == "" && len(doneReasoningRaw[outputIndex]) == 0 {
						continue
					}
					raw := reasoningPayload(outputIndex, output, doneReasoningRaw)
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamReasoningState,
						ReasoningState: &core.ReasoningState{
							ProviderID: target.ProviderID,
							Protocol:   core.ProviderProtocolOpenAIResponses,
							ModelID:    target.ModelID,
							Payload:    raw,
						},
						OutputIndex: &idx,
					}); err != nil {
						return "", err
					}
				case "function_call":
					call := output.AsFunctionCall()
					toolCount++
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamToolCall,
						ToolCall: provider.ToolCall{
							ID:        call.CallID,
							Name:      call.Name,
							Arguments: call.Arguments,
						},
						OutputIndex: &idx,
					}); err != nil {
						return "", err
					}
				case "tool_search_call":
					call := output.AsToolSearchCall()
					toolCount++
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamToolCall,
						ToolCall: provider.ToolCall{
							ID:        call.CallID,
							Name:      tools.ToolNameLoadTools,
							Arguments: toolSearchArgs[outputIndex],
						},
						OutputIndex: &idx,
					}); err != nil {
						return "", err
					}
				}
			}
			if toolCount > 0 {
				return provider.StopToolCalls, nil
			}
			return provider.StopCompleted, nil
		}
	}

	if err := stream.Err(); err != nil {
		return "", openaisdk.StreamReadError(ctx, protocolName, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	return "", httpclient.ProviderError(nil, true, errors.New("responses stream ended before terminal event"))
}

func upstreamError(code, message string) error {
	retryable := httpclient.IsRetryableErrorCode(code)
	detail := httpclient.SanitizeErrorText(message)
	switch {
	case code != "" && detail != "":
		return httpclient.ProviderError(nil, retryable, fmt.Errorf("responses upstream error (%s): %s", code, detail))
	case code != "":
		return httpclient.ProviderError(nil, retryable, fmt.Errorf("responses upstream error (%s)", code))
	case detail != "":
		return httpclient.ProviderError(nil, retryable, fmt.Errorf("responses upstream error: %s", detail))
	default:
		return httpclient.ProviderError(nil, false, errors.New("responses failed"))
	}
}

// validateOutputItems 在交付任何终态输出前统一校验拒答标志、工具声明边界、唯一 call_id 与推理密文大小上限。
func validateOutputItems(
	items []responses.ResponseOutputItemUnion,
	completed bool,
	flags requestFlags,
	doneReasoningRaw map[int]json.RawMessage,
) (bool, map[int]string, error) {
	var (
		refused        bool
		seenCalls      = make(map[string]bool)
		toolSearchArgs = make(map[int]string)
	)
	for index, output := range items {
		switch output.Type {
		case "message":
			msg := output.AsMessage()
			for _, part := range msg.Content {
				if part.Type == partRefusal && part.Refusal != "" {
					refused = true
				}
			}
		case "reasoning":
			reasoning := output.AsReasoning()
			if completed && (reasoning.EncryptedContent != "" || len(doneReasoningRaw[index]) > 0) {
				raw := reasoningPayload(index, output, doneReasoningRaw)
				if len(raw) == 0 || len(raw) > core.MaxReasoningStateBytes {
					return false, nil, errors.New("responses reasoning state payload exceeds size limit")
				}
			}
		case "function_call":
			if !flags.allowTools {
				return false, nil, errors.New("responses returned function_call when no tools were declared")
			}
			call := output.AsFunctionCall()
			if call.CallID == "" || call.Name == "" {
				return false, nil, errors.New("responses invalid function call identity")
			}
			if seenCalls[call.CallID] {
				return false, nil, errors.New("responses duplicate call_id")
			}
			seenCalls[call.CallID] = true
		case "tool_search_call":
			if !flags.allowToolSearch {
				return false, nil, errors.New("responses returned tool_search_call when tool search was not declared")
			}
			call := output.AsToolSearchCall()
			if call.Execution != responses.ResponseToolSearchCallExecutionClient {
				return false, nil, fmt.Errorf("responses unsupported tool_search_call execution %q", call.Execution)
			}
			if call.CallID == "" {
				return false, nil, errors.New("responses invalid client tool search call_id")
			}
			if seenCalls[call.CallID] {
				return false, nil, errors.New("responses duplicate call_id")
			}
			if completed {
				compact, err := compactJSONObject(json.RawMessage(call.JSON.Arguments.Raw()))
				if err != nil {
					return false, nil, err
				}
				toolSearchArgs[index] = compact
			}
			seenCalls[call.CallID] = true
		}
	}
	return refused, toolSearchArgs, nil
}

func reasoningPayload(
	index int,
	output responses.ResponseOutputItemUnion,
	doneReasoningRaw map[int]json.RawMessage,
) json.RawMessage {
	if raw := doneReasoningRaw[index]; len(raw) > 0 {
		return raw
	}
	return json.RawMessage(output.RawJSON())
}

func messagePartText(part responses.ResponseOutputMessageContentUnion) string {
	switch part.Type {
	case partOutputText:
		return part.Text
	case partRefusal:
		return part.Refusal
	default:
		return ""
	}
}

func resolveStopReason(resp *responses.Response, hasToolCalls, refused bool) (provider.StopReason, error) {
	switch resp.Status {
	case responses.ResponseStatusCompleted:
		if refused {
			return provider.StopRefused, nil
		}
		if hasToolCalls {
			return provider.StopToolCalls, nil
		}
		return provider.StopCompleted, nil
	case responses.ResponseStatusIncomplete:
		switch resp.IncompleteDetails.Reason {
		case "max_output_tokens":
			return provider.StopTruncated, nil
		case "content_filter":
			return provider.StopFiltered, nil
		default:
			return "", fmt.Errorf("responses unknown incomplete reason %q", resp.IncompleteDetails.Reason)
		}
	default:
		return "", fmt.Errorf("responses unexpected status %q", resp.Status)
	}
}

func decodeUsage(raw responses.ResponseUsage) core.Usage {
	var usage core.Usage
	if raw.JSON.InputTokens.Valid() {
		v := raw.InputTokens
		usage.InputTokens = &v
	}
	if raw.JSON.OutputTokens.Valid() {
		v := raw.OutputTokens
		usage.OutputTokens = &v
	}
	if raw.InputTokensDetails.JSON.CachedTokens.Valid() {
		v := raw.InputTokensDetails.CachedTokens
		usage.CacheReadInputTokens = &v
	}
	if !provider.ValidateUsage(usage, core.ProviderProtocolOpenAIResponses) {
		return core.Usage{}
	}
	return usage
}
