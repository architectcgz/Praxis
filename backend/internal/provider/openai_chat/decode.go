package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/respjson"
	"github.com/openai/openai-go/v4/packages/ssestream"

	"praxis/core"
	"praxis/internal/provider"
)

type streamedToolCall struct {
	id   string
	name strings.Builder
	args strings.Builder
}

func decodeResponse(
	resp *openai.ChatCompletion,
	providerID string,
	modelID string,
	reasoningFormat string,
	allowTools bool,
) (provider.Response, error) {
	if resp == nil {
		return provider.Response{}, provider.ContractError(errors.New("openai chat returned empty response"))
	}
	decoded, err := decodeCompletion(resp, providerID, modelID, reasoningFormat, allowTools)
	if err != nil {
		return provider.Response{}, provider.ContractError(err)
	}
	return decoded, nil
}

func decodeCompletion(
	resp *openai.ChatCompletion,
	providerID string,
	modelID string,
	reasoningFormat string,
	allowTools bool,
) (provider.Response, error) {
	if len(resp.Choices) == 0 {
		return provider.Response{}, errors.New("openai chat response missing choice")
	}
	choice := resp.Choices[0]
	reason := mapStopReason(choice.FinishReason)
	if reason == provider.StopUnknown {
		return provider.Response{}, fmt.Errorf("openai chat invalid finish_reason %q", choice.FinishReason)
	}

	var (
		blocks    = make([]core.ContentBlock, 0, 2+len(choice.Message.ToolCalls))
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
		refused   bool
	)

	reasoningText := extractReasoningExtra(choice.Message.JSON.ExtraFields)
	if reasoningText != "" {
		blocks = append(blocks, core.ThinkingBlock(reasoningText))
	}
	if choice.Message.Content != "" {
		textBuf.WriteString(choice.Message.Content)
		blocks = append(blocks, core.TextBlock(choice.Message.Content))
	}
	if choice.Message.Refusal != "" {
		refused = true
		textBuf.WriteString(choice.Message.Refusal)
		blocks = append(blocks, core.TextBlock(choice.Message.Refusal))
	}

	if !allowTools && (len(choice.Message.ToolCalls) > 0 || reason == provider.StopToolCalls) {
		return provider.Response{}, errors.New("openai chat returned tool calls when no tools were declared")
	}
	// 兼容部分中转站与国产模型在返回 tool_calls 时仍上报 finish_reason=="stop"。
	if allowTools && len(choice.Message.ToolCalls) > 0 && reason == provider.StopEndTurn {
		reason = provider.StopToolCalls
	}
	if reason == provider.StopToolCalls && len(choice.Message.ToolCalls) == 0 {
		return provider.Response{}, errors.New("openai chat tool_calls finish without calls")
	}

	if refused && (reason == provider.StopEndTurn || reason == provider.StopToolCalls) {
		reason = provider.StopRefused
	} else if reason == provider.StopToolCalls {
		seen := make(map[string]bool, len(choice.Message.ToolCalls))
		toolCalls = make([]provider.ToolCall, 0, len(choice.Message.ToolCalls))
		for _, call := range choice.Message.ToolCalls {
			if (call.Type != "" && call.Type != "function") || call.ID == "" || call.Function.Name == "" {
				return provider.Response{}, errors.New("openai chat invalid response tool call")
			}
			if seen[call.ID] {
				return provider.Response{}, errors.New("openai chat duplicate tool call ID")
			}
			seen[call.ID] = true
			toolCalls = append(toolCalls, provider.ToolCall{
				ID:        call.ID,
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			})
			blocks = append(blocks, core.ToolCallBlock(
				call.ID,
				call.Function.Name,
				json.RawMessage(call.Function.Arguments),
			))
		}
	}

	if (reason == provider.StopEndTurn || reason == provider.StopSequence) && len(blocks) == 0 {
		return provider.Response{}, errors.New("openai chat returned empty response content")
	}

	return provider.Response{
		Blocks:         blocks,
		Text:           textBuf.String(),
		ToolCalls:      toolCalls,
		ReasoningState: buildReasoningState(providerID, modelID, reasoningFormat, reasoningText),
		StopReason:     reason,
		Usage:          decodeUsage(resp.Usage),
	}, nil
}

func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[openai.ChatCompletionChunk],
	providerID string,
	modelID string,
	reasoningFormat string,
	allowTools bool,
	emit provider.EmitFunc,
) (provider.StopReason, error) {
	calls := make(map[int]*streamedToolCall)
	var (
		finishReason string
		refused      bool
		hasContent   bool
		reasoningBuf strings.Builder
	)

	for stream.Next() {
		chunk := stream.Current()
		if len(chunk.Choices) > 0 {
			if choice, ok := primaryChoice(chunk.Choices); ok {
				if reasoningDelta := extractReasoningExtra(choice.Delta.JSON.ExtraFields); reasoningDelta != "" {
					hasContent = true
					reasoningBuf.WriteString(reasoningDelta)
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamThinkingDelta,
						Text: reasoningDelta,
					}); err != nil {
						return "", err
					}
				}
				if choice.Delta.Content != "" {
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamTextDelta,
						Text: choice.Delta.Content,
					}); err != nil {
						return "", err
					}
				}
				if choice.Delta.Refusal != "" {
					refused = true
					hasContent = true
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamTextDelta,
						Text: choice.Delta.Refusal,
					}); err != nil {
						return "", err
					}
				}
				for _, delta := range choice.Delta.ToolCalls {
					if !allowTools {
						return "", provider.ContractError(
							errors.New("openai chat returned tool delta when no tools were declared"),
						)
					}
					if delta.Index < 0 {
						return "", provider.ContractError(errors.New("openai chat invalid tool delta index"))
					}
					index := int(delta.Index)
					call := calls[index]
					if call == nil {
						call = &streamedToolCall{}
						calls[index] = call
					}
					if delta.ID != "" {
						if call.id != "" && call.id != delta.ID {
							return "", provider.ContractError(errors.New("openai chat conflicting tool ID"))
						}
						call.id = delta.ID
					}
					if delta.Function.Name != "" {
						call.name.WriteString(delta.Function.Name)
					}
					if delta.Function.Arguments != "" {
						call.args.WriteString(delta.Function.Arguments)
					}
				}
				if choice.FinishReason != "" {
					finishReason = choice.FinishReason
				}
			}
		}

		if usage := decodeUsage(chunk.Usage); usage.HasUsage() {
			if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
				return "", err
			}
		}
	}

	if err := stream.Err(); err != nil {
		return "", provider.ClassifyOpenAIStreamError(ctx, protocolName, err)
	}
	if finishReason == "" {
		return "", provider.UpstreamError(true, 0, errors.New("openai chat stream ended before finish_reason"))
	}

	reason := mapStopReason(finishReason)
	if reason == provider.StopUnknown {
		return "", provider.ContractError(fmt.Errorf("openai chat invalid finish_reason %q", finishReason))
	}
	if !allowTools && (len(calls) > 0 || reason == provider.StopToolCalls) {
		return "", provider.ContractError(errors.New("openai chat returned tool calls when no tools were declared"))
	}
	if allowTools && len(calls) > 0 && reason == provider.StopEndTurn {
		reason = provider.StopToolCalls
	}
	if refused && (reason == provider.StopEndTurn || reason == provider.StopToolCalls) {
		return provider.StopRefused, nil
	}

	if state := buildReasoningState(providerID, modelID, reasoningFormat, reasoningBuf.String()); state != nil {
		if err := emit(provider.StreamEvent{
			Kind:           provider.StreamReasoningState,
			ReasoningState: state,
		}); err != nil {
			return "", err
		}
	}

	if reason == provider.StopToolCalls {
		if len(calls) == 0 {
			return "", provider.ContractError(errors.New("openai chat tool_calls finish without calls"))
		}
		seen := make(map[string]bool, len(calls))
		// 兼容非连续工具调用索引，按索引升序验证并输出。
		indices := slices.Sorted(maps.Keys(calls))
		built := make([]provider.ToolCall, 0, len(indices))
		for _, index := range indices {
			call := calls[index]
			name := call.name.String()
			if call.id == "" || name == "" || seen[call.id] {
				return "", provider.ContractError(errors.New("openai chat invalid tool identity or duplicate ID"))
			}
			seen[call.id] = true
			built = append(built, provider.ToolCall{
				ID:        call.id,
				Name:      name,
				Arguments: call.args.String(),
			})
		}
		for _, tc := range built {
			if err := emit(provider.StreamEvent{
				Kind:     provider.StreamToolCall,
				ToolCall: tc,
			}); err != nil {
				return "", err
			}
		}
		return reason, nil
	}

	if (reason == provider.StopEndTurn || reason == provider.StopSequence) && !hasContent {
		return "", provider.ContractError(errors.New("openai chat stream completed with empty content"))
	}
	return reason, nil
}

func primaryChoice(choices []openai.ChatCompletionChunkChoice) (openai.ChatCompletionChunkChoice, bool) {
	for _, choice := range choices {
		if choice.Index == 0 {
			return choice, true
		}
	}
	return openai.ChatCompletionChunkChoice{}, false
}

func extractReasoningExtra(extras map[string]respjson.Field) string {
	for _, key := range []string{"reasoning_content", "reasoning"} {
		field, ok := extras[key]
		if !ok || !field.Valid() {
			continue
		}
		var text string
		if json.Unmarshal([]byte(field.Raw()), &text) == nil && text != "" {
			return text
		}
	}
	return ""
}

func buildReasoningState(
	providerID string,
	modelID string,
	reasoningFormat string,
	reasoningText string,
) *core.ReasoningState {
	if reasoningText == "" {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(reasoningFormat), reasoningFormatNone) {
		return nil
	}
	encoded, err := json.Marshal(reasoningText)
	if err != nil || len(encoded) > core.MaxReasoningStateBytes {
		return nil
	}
	return &core.ReasoningState{
		ProviderID: providerID,
		Protocol:   core.ProtocolOpenAIChat,
		ModelID:    modelID,
		Payload:    encoded,
	}
}

func decodeUsage(raw openai.CompletionUsage) core.Usage {
	var usage core.Usage
	if raw.JSON.PromptTokens.Valid() {
		v := raw.PromptTokens
		usage.Input = &v
	}
	if raw.JSON.CompletionTokens.Valid() {
		v := raw.CompletionTokens
		usage.Output = &v
	}
	if raw.PromptTokensDetails.JSON.CachedTokens.Valid() {
		v := raw.PromptTokensDetails.CachedTokens
		usage.CacheRead = &v
	}
	if raw.CompletionTokensDetails.JSON.ReasoningTokens.Valid() {
		v := raw.CompletionTokensDetails.ReasoningTokens
		usage.Reasoning = &v
	}
	if !provider.ValidateUsage(usage, core.ProtocolOpenAIChat) {
		return core.Usage{}
	}
	return usage
}

func mapStopReason(reason string) provider.StopReason {
	switch reason {
	case "stop", "end_turn":
		return provider.StopEndTurn
	case "tool_calls", "function_call":
		return provider.StopToolCalls
	case "length", "max_tokens":
		return provider.StopMaxTokens
	case "content_filter":
		return provider.StopFiltered
	default:
		return provider.StopUnknown
	}
}
