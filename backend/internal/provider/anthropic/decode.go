package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"

	"praxis/core"
	"praxis/internal/provider"
)

type usageCounts struct {
	input      *int64
	output     *int64
	cacheRead  *int64
	cacheWrite *int64
}

func decodeResponse(
	msg *sdk.Message,
	providerID string,
	modelID string,
	allowTools bool,
) (provider.Response, error) {
	if msg == nil {
		return provider.Response{}, provider.ContractError(errors.New("anthropic returned empty message"))
	}
	decoded, err := decodeMessage(msg, providerID, modelID, allowTools)
	if err != nil {
		return provider.Response{}, provider.ContractError(err)
	}
	return decoded, nil
}

func decodeMessage(
	msg *sdk.Message,
	providerID string,
	modelID string,
	allowTools bool,
) (provider.Response, error) {
	reason, err := validateMessage(msg, allowTools)
	if err != nil {
		return provider.Response{}, err
	}

	normalFinish := isNormalFinish(reason)
	var (
		blocks           = make([]core.ContentBlock, 0, len(msg.Content))
		textBuf          strings.Builder
		toolCalls        []provider.ToolCall
		reasoningRawList []json.RawMessage
	)
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				textBuf.WriteString(block.Text)
				blocks = append(blocks, core.TextBlock(block.Text))
			}

		case "thinking":
			if block.Thinking != "" {
				blocks = append(blocks, core.ThinkingBlock(block.Thinking))
			}
			if normalFinish && block.Signature != "" {
				reasoningRawList = append(reasoningRawList, json.RawMessage(block.RawJSON()))
			}

		case "redacted_thinking":
			if normalFinish {
				reasoningRawList = append(reasoningRawList, json.RawMessage(block.RawJSON()))
			}

		case "tool_use":
			if normalFinish {
				args := string(block.Input)
				toolCalls = append(toolCalls, provider.ToolCall{
					ID:        block.ID,
					Name:      block.Name,
					Arguments: args,
				})
				blocks = append(blocks, core.ToolCallBlock(block.ID, block.Name, json.RawMessage(args)))
			}
		}
	}

	if normalFinish && len(blocks) == 0 {
		return provider.Response{}, errors.New("anthropic returned empty response content")
	}

	var reasoningState *core.ReasoningState
	if packed := packReasoningPayloads(reasoningRawList); len(packed) > 0 &&
		len(packed) <= core.MaxReasoningStateBytes {
		reasoningState = &core.ReasoningState{
			ProviderID: providerID,
			Protocol:   core.ProtocolAnthropic,
			ModelID:    modelID,
			Payload:    packed,
		}
	}

	var counts usageCounts
	return provider.Response{
		Blocks:         blocks,
		Text:           textBuf.String(),
		ToolCalls:      toolCalls,
		ReasoningState: reasoningState,
		StopReason:     reason,
		Usage:          counts.applyMessageUsage(msg.Usage),
	}, nil
}

func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[sdk.MessageStreamEventUnion],
	providerID string,
	modelID string,
	allowTools bool,
	emit provider.EmitFunc,
) (provider.StopReason, error) {
	var (
		acc          sdk.Message
		counts       usageCounts
		toolInputs   = make(map[int]*strings.Builder)
		hasToolDelta = make(map[int]bool)
		hasContent   bool
	)

	for stream.Next() {
		event := stream.Current()
		if err := acc.Accumulate(event); err != nil {
			return "", provider.ContractError(fmt.Errorf("accumulate anthropic stream event: %w", err))
		}

		switch event.Type {
		case "message_start":
			if usage := counts.applyMessageUsage(event.Message.Usage); usage.HasUsage() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

		case "content_block_start":
			index := int(event.Index)
			switch event.ContentBlock.Type {
			case "text":
				if event.ContentBlock.Text != "" {
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind:        provider.StreamTextDelta,
						Text:        event.ContentBlock.Text,
						OutputIndex: &index,
					}); err != nil {
						return "", err
					}
				}
			case "thinking":
				if event.ContentBlock.Thinking != "" {
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind:        provider.StreamThinkingDelta,
						Text:        event.ContentBlock.Thinking,
						OutputIndex: &index,
					}); err != nil {
						return "", err
					}
				}
			case "tool_use":
				if !allowTools {
					return "", provider.ContractError(
						errors.New("anthropic returned tool_use when no tools were declared"),
					)
				}
				if index < len(acc.Content) {
					var b strings.Builder
					b.Write(acc.Content[index].Input)
					toolInputs[index] = &b
				}
			}

		case "content_block_delta":
			index := int(event.Index)
			switch event.Delta.Type {
			case "text_delta":
				if event.Delta.Text != "" {
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind:        provider.StreamTextDelta,
						Text:        event.Delta.Text,
						OutputIndex: &index,
					}); err != nil {
						return "", err
					}
				}
			case "thinking_delta":
				if event.Delta.Thinking != "" {
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind:        provider.StreamThinkingDelta,
						Text:        event.Delta.Thinking,
						OutputIndex: &index,
					}); err != nil {
						return "", err
					}
				}
			case "input_json_delta":
				if event.Delta.PartialJSON != "" {
					b := toolInputs[index]
					if b == nil || !hasToolDelta[index] {
						b = &strings.Builder{}
						toolInputs[index] = b
						hasToolDelta[index] = true
					}
					b.WriteString(event.Delta.PartialJSON)
				}
			}

		case "message_delta":
			if usage := counts.applyDeltaUsage(event.Usage); usage.HasUsage() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

		case "message_stop":
			return finishStream(&acc, providerID, modelID, allowTools, toolInputs, hasContent, emit)
		}
	}

	if err := stream.Err(); err != nil {
		return "", streamReadError(ctx, err)
	}
	return "", provider.UpstreamError(true, 0, errors.New("anthropic stream ended before message_stop"))
}

func finishStream(
	acc *sdk.Message,
	providerID string,
	modelID string,
	allowTools bool,
	toolInputs map[int]*strings.Builder,
	hasContent bool,
	emit provider.EmitFunc,
) (provider.StopReason, error) {
	reason, err := validateMessage(acc, allowTools)
	if err != nil {
		return "", provider.ContractError(err)
	}
	if !isNormalFinish(reason) {
		return reason, nil
	}

	var reasoningRawList []json.RawMessage
	toolCount := 0
	for i, block := range acc.Content {
		index := i
		switch block.Type {
		case "thinking":
			if block.Signature != "" {
				reasoningRawList = append(reasoningRawList, json.RawMessage(block.RawJSON()))
			}
		case "redacted_thinking":
			reasoningRawList = append(reasoningRawList, json.RawMessage(block.RawJSON()))
		case "tool_use":
			toolCount++
			args := string(block.Input)
			if b, ok := toolInputs[index]; ok && b != nil {
				args = b.String()
			}
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamToolCall,
				ToolCall: provider.ToolCall{
					ID:        block.ID,
					Name:      block.Name,
					Arguments: args,
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		}
	}
	if !hasContent && toolCount == 0 {
		return "", provider.ContractError(errors.New("anthropic stream completed with empty content"))
	}
	if packed := packReasoningPayloads(reasoningRawList); len(packed) > 0 &&
		len(packed) <= core.MaxReasoningStateBytes {
		if err := emit(provider.StreamEvent{
			Kind: provider.StreamReasoningState,
			ReasoningState: &core.ReasoningState{
				ProviderID: providerID,
				Protocol:   core.ProtocolAnthropic,
				ModelID:    modelID,
				Payload:    packed,
			},
		}); err != nil {
			return "", err
		}
	}
	return reason, nil
}

func validateMessage(msg *sdk.Message, allowTools bool) (provider.StopReason, error) {
	reason := mapStopReason(msg.StopReason)
	if reason == provider.StopUnknown {
		return "", fmt.Errorf("anthropic invalid stop_reason %q", msg.StopReason)
	}
	if !allowTools && reason == provider.StopToolCalls {
		return "", errors.New("anthropic returned tool_use stop_reason when no tools were declared")
	}

	normalFinish := isNormalFinish(reason)
	seenTools := make(map[string]bool)
	toolCount := 0
	for _, block := range msg.Content {
		switch block.Type {
		case "thinking":
			if normalFinish && block.Signature != "" {
				if rawLen := len(block.RawJSON()); rawLen == 0 || rawLen > core.MaxReasoningStateBytes {
					return "", errors.New("anthropic reasoning state payload exceeds size limit")
				}
			}
		case "redacted_thinking":
			if normalFinish {
				if rawLen := len(block.RawJSON()); rawLen == 0 || rawLen > core.MaxReasoningStateBytes {
					return "", errors.New("anthropic reasoning state payload exceeds size limit")
				}
			}
		case "tool_use":
			if !allowTools {
				return "", errors.New("anthropic returned tool_use when no tools were declared")
			}
			if block.ID == "" || block.Name == "" {
				return "", errors.New("anthropic invalid tool_use identity")
			}
			if seenTools[block.ID] {
				return "", errors.New("anthropic duplicate tool_use ID")
			}
			seenTools[block.ID] = true
			toolCount++
		}
	}
	if normalFinish && reason == provider.StopToolCalls && toolCount == 0 {
		return "", errors.New("anthropic tool_use stop_reason without tool blocks")
	}
	if normalFinish && toolCount > 0 && (reason == provider.StopEndTurn || reason == provider.StopSequence) {
		reason = provider.StopToolCalls
	}
	return reason, nil
}

func (c *usageCounts) applyMessageUsage(usage sdk.Usage) core.Usage {
	next := *c
	if usage.JSON.InputTokens.Valid() {
		v := usage.InputTokens
		next.input = &v
	}
	if usage.JSON.OutputTokens.Valid() {
		v := usage.OutputTokens
		next.output = &v
	}
	if usage.JSON.CacheReadInputTokens.Valid() {
		v := usage.CacheReadInputTokens
		next.cacheRead = &v
	}
	if usage.JSON.CacheCreationInputTokens.Valid() {
		v := usage.CacheCreationInputTokens
		next.cacheWrite = &v
	}
	normalized, ok := next.normalize()
	if !ok {
		return core.Usage{}
	}
	*c = next
	return normalized
}

func (c *usageCounts) applyDeltaUsage(usage sdk.MessageDeltaUsage) core.Usage {
	next := *c
	if usage.JSON.InputTokens.Valid() {
		v := usage.InputTokens
		next.input = &v
	}
	if usage.JSON.OutputTokens.Valid() {
		v := usage.OutputTokens
		next.output = &v
	}
	if usage.JSON.CacheReadInputTokens.Valid() {
		v := usage.CacheReadInputTokens
		next.cacheRead = &v
	}
	if usage.JSON.CacheCreationInputTokens.Valid() {
		v := usage.CacheCreationInputTokens
		next.cacheWrite = &v
	}
	normalized, ok := next.normalize()
	if !ok {
		return core.Usage{}
	}
	*c = next
	return normalized
}

func (c usageCounts) normalize() (core.Usage, bool) {
	raw := core.Usage{
		Input:      c.input,
		Output:     c.output,
		CacheRead:  c.cacheRead,
		CacheWrite: c.cacheWrite,
	}
	if !provider.ValidateUsage(raw, core.ProtocolAnthropic) {
		return core.Usage{}, false
	}
	var totalInput *int64
	if raw.Input != nil {
		total := *raw.Input
		for _, count := range []*int64{raw.CacheRead, raw.CacheWrite} {
			if count != nil {
				total += *count
			}
		}
		totalInput = &total
	}
	return core.Usage{
		Input:      totalInput,
		Output:     raw.Output,
		CacheRead:  raw.CacheRead,
		CacheWrite: raw.CacheWrite,
	}, true
}

func isNormalFinish(reason provider.StopReason) bool {
	return reason == provider.StopEndTurn ||
		reason == provider.StopSequence ||
		reason == provider.StopToolCalls
}

func mapStopReason(reason sdk.StopReason) provider.StopReason {
	switch reason {
	case sdk.StopReasonEndTurn:
		return provider.StopEndTurn
	case sdk.StopReasonToolUse:
		return provider.StopToolCalls
	case sdk.StopReasonMaxTokens, sdk.StopReasonModelContextWindowExceeded:
		return provider.StopMaxTokens
	case sdk.StopReasonPauseTurn:
		return provider.StopPaused
	case sdk.StopReasonRefusal:
		return provider.StopRefused
	case sdk.StopReasonStopSequence:
		return provider.StopSequence
	default:
		return provider.StopUnknown
	}
}

func streamReadError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		return sseError(apiErr)
	}
	return provider.ClassifyNonAPIError(err)
}

func sseError(apiErr *sdk.Error) error {
	errType := string(apiErr.Type())
	retryable := provider.IsRetryableErrorCode(errType) ||
		provider.IsRetryableErrorCode(string(apiErr.ErrorCode()))
	detail := provider.SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = provider.SanitizeErrorText(apiErr.RawJSON())
	}
	if errType != "" {
		return provider.UpstreamError(
			retryable,
			0,
			fmt.Errorf("anthropic upstream error (%s): %s", errType, detail),
		)
	}
	return provider.UpstreamError(retryable, 0, fmt.Errorf("anthropic upstream error: %s", detail))
}
