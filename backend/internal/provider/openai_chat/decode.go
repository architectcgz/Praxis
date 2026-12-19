package openaichat

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/ssestream"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/openaisdk"
	"praxis/internal/provider/streaming"
)

// decodeResponse 解码非流式 Chat Completions 响应并校验 B4 契约与工具声明边界。
func decodeResponse(resp *openai.ChatCompletion, allowTools bool) (provider.Response, error) {
	if resp == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("openai chat returned empty response"))
	}
	decoded, err := decodeCompletion(resp, allowTools)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	return decoded, nil
}

func decodeCompletion(resp *openai.ChatCompletion, allowTools bool) (provider.Response, error) {
	if len(resp.Choices) == 0 {
		return provider.Response{}, errors.New("openai chat response missing choice")
	}
	choice := resp.Choices[0]
	reason := mapStopReason(choice.FinishReason)
	if reason == provider.StopUnknown {
		return provider.Response{}, fmt.Errorf("openai chat invalid finish_reason %q", choice.FinishReason)
	}

	var (
		blocks    = make([]core.ContentBlock, 0)
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
		refused   bool
	)
	if choice.Message.Content != "" {
		textBuf.WriteString(choice.Message.Content)
		blocks = append(blocks, core.NewTextBlock(choice.Message.Content))
	}
	if choice.Message.Refusal != "" {
		refused = true
		textBuf.WriteString(choice.Message.Refusal)
		blocks = append(blocks, core.NewTextBlock(choice.Message.Refusal))
	}

	if !allowTools && (len(choice.Message.ToolCalls) > 0 || reason == provider.StopToolCalls) {
		return provider.Response{}, errors.New("openai chat returned tool calls when no tools were declared")
	}
	if reason == provider.StopToolCalls && len(choice.Message.ToolCalls) == 0 {
		return provider.Response{}, errors.New("openai chat tool_calls finish without calls")
	}
	if reason == provider.StopCompleted && len(choice.Message.ToolCalls) > 0 {
		return provider.Response{}, errors.New("openai chat tool calls conflict with finish_reason")
	}

	if refused && (reason == provider.StopCompleted || reason == provider.StopToolCalls) {
		reason = provider.StopRefused
	} else if reason == provider.StopToolCalls {
		seen := make(map[string]bool, len(choice.Message.ToolCalls))
		toolCalls = make([]provider.ToolCall, 0, len(choice.Message.ToolCalls))
		for _, call := range choice.Message.ToolCalls {
			if call.Type != "function" || call.ID == "" || call.Function.Name == "" {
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
			blocks = append(blocks, core.NewToolCallBlock(call.ID, call.Function.Name, call.Function.Arguments))
		}
	}

	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: reason,
		Usage:      decodeUsage(resp.Usage),
	}, nil
}

// decodeStream 逐片消费官方 SDK SSE 流，兼容 usage 位于空 choices 尾片或随终态 choice 到达的情况。
func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[openai.ChatCompletionChunk],
	allowTools bool,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	calls := make(map[int]*provider.ToolCall)
	var (
		finishReason string
		refused      bool
	)

	for stream.Next() {
		chunk := stream.Current()
		if len(chunk.Choices) > 0 {
			choice, ok := primaryChoice(chunk.Choices)
			if ok {
				if choice.Delta.Content != "" {
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamTextDelta,
						Text: choice.Delta.Content,
					}); err != nil {
						return "", err
					}
				}
				if choice.Delta.Refusal != "" {
					refused = true
					if err := emit(provider.StreamEvent{
						Kind: provider.StreamTextDelta,
						Text: choice.Delta.Refusal,
					}); err != nil {
						return "", err
					}
				}
				for _, delta := range choice.Delta.ToolCalls {
					if !allowTools {
						return "", httpclient.ContractError(
							errors.New("openai chat returned tool delta when no tools were declared"),
						)
					}
					if delta.Index < 0 {
						return "", httpclient.ContractError(errors.New("openai chat invalid tool delta index"))
					}
					index := int(delta.Index)
					call := calls[index]
					if call == nil {
						call = &provider.ToolCall{}
						calls[index] = call
					}
					if delta.ID != "" {
						if call.ID != "" && call.ID != delta.ID {
							return "", httpclient.ContractError(errors.New("openai chat conflicting tool ID"))
						}
						call.ID = delta.ID
					}
					call.Name += delta.Function.Name
					call.Arguments += delta.Function.Arguments
				}
				if choice.FinishReason != "" {
					finishReason = choice.FinishReason
				}
			}
		}

		if usage := decodeUsage(chunk.Usage); usage.Reported() {
			if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
				return "", err
			}
		}
	}

	if err := stream.Err(); err != nil {
		return "", openaisdk.StreamReadError(ctx, protocolName, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if finishReason == "" {
		return "", httpclient.ProviderError(
			nil,
			true,
			errors.New("openai chat stream ended before finish_reason"),
		)
	}

	reason := mapStopReason(finishReason)
	if reason == provider.StopUnknown {
		return "", httpclient.ContractError(fmt.Errorf("openai chat invalid finish_reason %q", finishReason))
	}
	if !allowTools && (len(calls) > 0 || reason == provider.StopToolCalls) {
		return "", httpclient.ContractError(errors.New("openai chat returned tool calls when no tools were declared"))
	}
	if refused && (reason == provider.StopCompleted || reason == provider.StopToolCalls) {
		return provider.StopRefused, nil
	}
	if reason == provider.StopToolCalls {
		if len(calls) == 0 {
			return "", httpclient.ContractError(errors.New("openai chat tool_calls finish without calls"))
		}
		seen := make(map[string]bool, len(calls))
		indices := slices.Sorted(maps.Keys(calls))
		// 全部校验通过后再发送工具调用，避免部分调用提前生效。
		for position, index := range indices {
			call := calls[index]
			if position != index || call.ID == "" || call.Name == "" || seen[call.ID] {
				return "", httpclient.ContractError(
					errors.New("openai chat invalid tool index, identity, or duplicate ID"),
				)
			}
			seen[call.ID] = true
		}
		for _, index := range indices {
			if err := emit(provider.StreamEvent{
				Kind:     provider.StreamToolCall,
				ToolCall: *calls[index],
			}); err != nil {
				return "", err
			}
		}
	} else if reason == provider.StopCompleted && len(calls) > 0 {
		return "", httpclient.ContractError(errors.New("openai chat tool calls conflict with finish_reason"))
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

func decodeUsage(raw openai.CompletionUsage) core.Usage {
	var usage core.Usage
	if raw.JSON.PromptTokens.Valid() {
		v := raw.PromptTokens
		usage.InputTokens = &v
	}
	if raw.JSON.CompletionTokens.Valid() {
		v := raw.CompletionTokens
		usage.OutputTokens = &v
	}
	if raw.PromptTokensDetails.JSON.CachedTokens.Valid() {
		v := raw.PromptTokensDetails.CachedTokens
		usage.CacheReadInputTokens = &v
	}
	if !provider.ValidateUsage(usage, core.ProviderProtocolOpenAIChatCompletions) {
		return core.Usage{}
	}
	return usage
}

// mapStopReason 将 finish_reason 映射为统一结束语义；空值或未知值返回 StopUnknown。
func mapStopReason(reason string) provider.StopReason {
	switch reason {
	case "stop":
		return provider.StopCompleted
	case "tool_calls":
		return provider.StopToolCalls
	case "length":
		return provider.StopTruncated
	case "content_filter":
		return provider.StopFiltered
	default:
		return provider.StopUnknown
	}
}
