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

func decodeResponse(
	resp *responses.Response,
	target core.ModelSpec,
	allowTools bool,
) (provider.Response, error) {
	if resp == nil {
		return provider.Response{}, provider.ContractError(errors.New("responses returned empty response"))
	}
	if resp.Status == responses.ResponseStatusFailed {
		return provider.Response{Usage: decodeUsage(resp.Usage)}, upstreamError(
			string(resp.Error.Code),
			resp.Error.Message,
		)
	}
	decoded, err := decodeSnapshot(resp, decodeUsage(resp.Usage), target, allowTools)
	if err != nil {
		return provider.Response{}, provider.ContractError(err)
	}
	return decoded, nil
}

func decodeSnapshot(
	resp *responses.Response,
	usage core.Usage,
	target core.ModelSpec,
	allowTools bool,
) (provider.Response, error) {
	if resp.Status != responses.ResponseStatusCompleted && resp.Status != responses.ResponseStatusIncomplete {
		return provider.Response{}, fmt.Errorf("responses unexpected synchronous status %q", resp.Status)
	}

	completed := resp.Status == responses.ResponseStatusCompleted
	refused, err := validateOutputItems(resp.Output, completed, allowTools, nil)
	if err != nil {
		return provider.Response{}, err
	}

	var (
		blocks           = make([]core.ContentBlock, 0, len(resp.Output))
		textBuf          strings.Builder
		toolCalls        []provider.ToolCall
		reasoningRawList []json.RawMessage
	)
	emitTerminal := completed && !refused
	for _, output := range resp.Output {
		switch output.Type {
		case "message":
			msg := output.AsMessage()
			for _, part := range msg.Content {
				text := messagePartText(part)
				if text != "" {
					textBuf.WriteString(text)
					blocks = append(blocks, core.TextBlock(text))
				}
			}
		case "reasoning":
			reasoning := output.AsReasoning()
			for _, summary := range reasoning.Summary {
				if summary.Text != "" {
					blocks = append(blocks, core.ThinkingBlock(summary.Text))
				}
			}
			for _, content := range reasoning.Content {
				if content.Text != "" {
					blocks = append(blocks, core.ThinkingBlock(content.Text))
				}
			}
			if emitTerminal && reasoning.EncryptedContent != "" {
				reasoningRawList = append(reasoningRawList, json.RawMessage(output.RawJSON()))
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
			blocks = append(blocks, core.ToolCallBlock(
				call.CallID,
				call.Name,
				json.RawMessage(call.Arguments),
			))
		}
	}

	reason, err := resolveStopReason(resp, len(toolCalls) > 0, refused)
	if err != nil {
		return provider.Response{}, err
	}
	if completed && !refused && len(blocks) == 0 {
		return provider.Response{}, errors.New("responses returned empty response content")
	}

	var reasoningState *core.ReasoningState
	if packed := packReasoningPayloads(reasoningRawList); len(packed) > 0 &&
		len(packed) <= core.MaxReasoningStateBytes {
		reasoningState = &core.ReasoningState{
			ProviderID: target.ProviderID,
			Protocol:   core.ProtocolOpenAIResponses,
			ModelID:    target.ModelID,
			Payload:    packed,
		}
	}

	return provider.Response{
		Blocks:         blocks,
		Text:           textBuf.String(),
		ToolCalls:      toolCalls,
		ReasoningState: reasoningState,
		StopReason:     reason,
		Usage:          usage,
	}, nil
}

func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[responses.ResponseStreamEventUnion],
	target core.ModelSpec,
	allowTools bool,
	emit provider.EmitFunc,
) (provider.StopReason, error) {
	emitted := make(map[partKey]*strings.Builder)
	doneReasoningRaw := make(map[int]json.RawMessage)
	refused := false
	hasContent := false

	emitDelta := func(key partKey, delta string, kind provider.StreamEventKind) error {
		if delta == "" {
			return nil
		}
		hasContent = true
		outputIndex := key.outputIndex
		if err := emit(provider.StreamEvent{
			Kind:        kind,
			Text:        delta,
			OutputIndex: &outputIndex,
		}); err != nil {
			return err
		}
		b := emitted[key]
		if b == nil {
			b = &strings.Builder{}
			emitted[key] = b
		}
		b.WriteString(delta)
		return nil
	}

	flushSuffix := func(key partKey, full string, kind provider.StreamEventKind) error {
		if full == "" {
			return nil
		}
		already := ""
		if b := emitted[key]; b != nil {
			already = b.String()
		}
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
			if usage := decodeUsage(resp.Usage); usage.HasUsage() {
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
				return "", provider.ContractError(errors.New("responses inconsistent terminal status"))
			}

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

			if usage := decodeUsage(resp.Usage); usage.HasUsage() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

			snapshotRefused, err := validateOutputItems(resp.Output, completed, allowTools, doneReasoningRaw)
			if err != nil {
				return "", provider.ContractError(err)
			}
			refused = refused || snapshotRefused

			if !completed {
				reason, err := resolveStopReason(&resp, false, refused)
				if err != nil {
					return "", provider.ContractError(err)
				}
				return reason, nil
			}
			if refused {
				return provider.StopRefused, nil
			}

			var reasoningRawList []json.RawMessage
			toolCount := 0
			for outputIndex, output := range resp.Output {
				idx := outputIndex
				switch output.Type {
				case "reasoning":
					reasoning := output.AsReasoning()
					if reasoning.EncryptedContent == "" && len(doneReasoningRaw[outputIndex]) == 0 {
						continue
					}
					reasoningRawList = append(reasoningRawList, reasoningPayload(outputIndex, output, doneReasoningRaw))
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
				}
			}
			if !hasContent && toolCount == 0 {
				return "", provider.ContractError(errors.New("responses stream completed with empty content"))
			}
			if packed := packReasoningPayloads(reasoningRawList); len(packed) > 0 &&
				len(packed) <= core.MaxReasoningStateBytes {
				if err := emit(provider.StreamEvent{
					Kind: provider.StreamReasoningState,
					ReasoningState: &core.ReasoningState{
						ProviderID: target.ProviderID,
						Protocol:   core.ProtocolOpenAIResponses,
						ModelID:    target.ModelID,
						Payload:    packed,
					},
				}); err != nil {
					return "", err
				}
			}
			if toolCount > 0 {
				return provider.StopToolCalls, nil
			}
			return provider.StopEndTurn, nil
		}
	}

	if err := stream.Err(); err != nil {
		return "", provider.ClassifyOpenAIStreamError(ctx, protocolName, err)
	}
	return "", provider.UpstreamError(true, 0, errors.New("responses stream ended before terminal event"))
}

func upstreamError(code, message string) error {
	retryable := provider.IsRetryableErrorCode(code)
	detail := provider.SanitizeErrorText(message)
	switch {
	case code != "" && detail != "":
		return provider.UpstreamError(retryable, 0, fmt.Errorf("responses upstream error (%s): %s", code, detail))
	case code != "":
		return provider.UpstreamError(retryable, 0, fmt.Errorf("responses upstream error (%s)", code))
	case detail != "":
		return provider.UpstreamError(retryable, 0, fmt.Errorf("responses upstream error: %s", detail))
	default:
		return provider.UpstreamError(false, 0, errors.New("responses failed"))
	}
}

func validateOutputItems(
	items []responses.ResponseOutputItemUnion,
	completed bool,
	allowTools bool,
	doneReasoningRaw map[int]json.RawMessage,
) (bool, error) {
	var (
		refused   bool
		seenCalls = make(map[string]bool)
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
					return false, errors.New("responses reasoning state payload exceeds size limit")
				}
			}
		case "function_call":
			if !allowTools {
				return false, errors.New("responses returned function_call when no tools were declared")
			}
			call := output.AsFunctionCall()
			if call.CallID == "" || call.Name == "" {
				return false, errors.New("responses invalid function call identity")
			}
			if seenCalls[call.CallID] {
				return false, errors.New("responses duplicate call_id")
			}
			seenCalls[call.CallID] = true
		}
	}
	return refused, nil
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
		return provider.StopEndTurn, nil
	case responses.ResponseStatusIncomplete:
		switch resp.IncompleteDetails.Reason {
		case "max_output_tokens":
			return provider.StopMaxTokens, nil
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
		usage.Input = &v
	}
	if raw.JSON.OutputTokens.Valid() {
		v := raw.OutputTokens
		usage.Output = &v
	}
	if raw.InputTokensDetails.JSON.CachedTokens.Valid() {
		v := raw.InputTokensDetails.CachedTokens
		usage.CacheRead = &v
	}
	if raw.OutputTokensDetails.JSON.ReasoningTokens.Valid() {
		v := raw.OutputTokensDetails.ReasoningTokens
		usage.Reasoning = &v
	}
	if !provider.ValidateUsage(usage, core.ProtocolOpenAIResponses) {
		return core.Usage{}
	}
	return usage
}
