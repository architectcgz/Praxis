package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
)

type decoder struct {
	allowTools bool
}

// decodeResponse 解码非流式 Chat Completions JSON 响应并校验 B4 契约与工具声明边界。
func decodeResponse(data []byte, allowTools bool) (provider.Response, error) {
	fields, err := parseJSONObject(data)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai chat response: %w", err))
	}
	if hasErr, err := decodeChatErrorEnvelope(fields); hasErr {
		return provider.Response{}, err
	}
	if err := validateRequiredFields(fields, "id", "object", "created", "model", "choices"); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai chat response: %w", err))
	}
	var raw chatCompletionResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai chat response: %w", err))
	}
	if raw.Object != objectChatCompletion || raw.ID == "" || raw.Model == "" || raw.Created < 0 {
		return provider.Response{}, httpclient.ContractError(errors.New("openai chat invalid response identity"))
	}
	if len(raw.Choices) != 1 {
		return provider.Response{}, httpclient.ContractError(errors.New("openai chat requires exactly one choice"))
	}
	choice := raw.Choices[0]
	if choice.Index == nil || *choice.Index != 0 || choice.Message == nil || choice.FinishReason == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("openai chat invalid response choice"))
	}
	if choice.Message.Role != roleAssistant {
		return provider.Response{}, httpclient.ContractError(errors.New("openai chat invalid response message role"))
	}

	reason := mapStopReason(*choice.FinishReason)
	if reason == provider.StopUnknown {
		return provider.Response{}, httpclient.ContractError(
			fmt.Errorf("openai chat invalid finish_reason %q", *choice.FinishReason),
		)
	}

	var (
		blocks    []core.ContentBlock
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
		refused   bool
	)
	if choice.Message.Content != nil && *choice.Message.Content != "" {
		textBuf.WriteString(*choice.Message.Content)
		blocks = append(blocks, core.NewTextBlock(*choice.Message.Content))
	}
	if choice.Message.Refusal != nil && *choice.Message.Refusal != "" {
		refused = true
		textBuf.WriteString(*choice.Message.Refusal)
		blocks = append(blocks, core.NewTextBlock(*choice.Message.Refusal))
	}

	if !allowTools && (len(choice.Message.ToolCalls) > 0 || reason == provider.StopToolCalls) {
		return provider.Response{}, httpclient.ContractError(
			errors.New("openai chat returned tool calls when no tools were declared"),
		)
	}
	if reason == provider.StopToolCalls && len(choice.Message.ToolCalls) == 0 {
		return provider.Response{}, httpclient.ContractError(
			errors.New("openai chat tool_calls finish without calls"),
		)
	}
	if reason == provider.StopCompleted && len(choice.Message.ToolCalls) > 0 {
		return provider.Response{}, httpclient.ContractError(
			errors.New("openai chat tool calls conflict with finish_reason"),
		)
	}

	if refused && (reason == provider.StopCompleted || reason == provider.StopToolCalls) {
		reason = provider.StopRefused
	} else if reason == provider.StopToolCalls {
		seen := make(map[string]bool, len(choice.Message.ToolCalls))
		toolCalls = make([]provider.ToolCall, 0, len(choice.Message.ToolCalls))
		for _, call := range choice.Message.ToolCalls {
			if seen[call.ID] {
				return provider.Response{}, httpclient.ContractError(errors.New("openai chat duplicate tool call ID"))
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
		Usage:      decodeChatUsage(raw.Usage),
	}, nil
}

// Decode 只支持 choice 0；finish_reason 后继续读取 Usage，收到 [DONE] 后按契约释放工具调用。
func (d decoder) Decode(
	ctx context.Context,
	reader *streaming.SSEReader,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	calls := map[int]*provider.ToolCall{}
	stopReason, refused, usageSeen := "", false, false
	var identity *chatCompletionChunk

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		event, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return "", streaming.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		data := strings.TrimSpace(event.Data)
		if event.Type != "" && event.Type != sseEventMessage {
			return "", errors.New("openai chat unexpected SSE event type")
		}
		if data == sseDoneMarker {
			return d.finishStream(stopReason, refused, calls, emit)
		}
		chunk, err := decodeChunk([]byte(data))
		if err != nil {
			if _, isCore := errors.AsType[*core.Error](err); isCore {
				return "", err
			}
			return "", fmt.Errorf("decode openai chat stream event: %w", err)
		}
		if identity == nil {
			identity = &chunk
		} else if identity.ID != chunk.ID {
			return "", errors.New("openai chat conflicting chunk identity")
		}
		if usageSeen {
			return "", errors.New("openai chat chunk after final usage")
		}
		if len(chunk.Choices) == 0 {
			if chunk.Usage == nil || stopReason == "" {
				return "", errors.New("openai chat invalid usage chunk order")
			}
			usageSeen = true
		} else if chunk.Usage != nil {
			return "", errors.New("openai chat usage requires empty choices")
		}
		if err := d.emitChatUsage(chunk.Usage, emit); err != nil {
			return "", err
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if stopReason != "" {
			return "", errors.New("openai chat received choice after finish_reason")
		}
		for _, text := range []*string{choice.Delta.Content, choice.Delta.Refusal} {
			if text != nil && *text != "" {
				if err := emit(provider.StreamEvent{Kind: provider.StreamTextDelta, Text: *text}); err != nil {
					return "", err
				}
			}
		}
		refused = refused || (choice.Delta.Refusal != nil && *choice.Delta.Refusal != "")
		for _, delta := range choice.Delta.ToolCalls {
			if !d.allowTools {
				return "", errors.New("openai chat returned tool delta when no tools were declared")
			}
			call := calls[*delta.Index]
			if call == nil {
				call = &provider.ToolCall{}
				calls[*delta.Index] = call
			}
			if delta.ID != nil {
				if call.ID != "" && call.ID != *delta.ID {
					return "", errors.New("openai chat conflicting tool ID")
				}
				call.ID = *delta.ID
			}
			if delta.Function != nil {
				if delta.Function.Name != nil {
					call.Name += *delta.Function.Name
				}
				if delta.Function.Arguments != nil {
					call.Arguments += *delta.Function.Arguments
				}
			}
		}
		if choice.FinishReason != nil {
			stopReason = *choice.FinishReason
		}
	}
}

func (d decoder) finishStream(
	stopReason string,
	refused bool,
	calls map[int]*provider.ToolCall,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	reason := mapStopReason(stopReason)
	if reason == provider.StopUnknown {
		return "", fmt.Errorf("openai chat invalid finish_reason %q", stopReason)
	}
	if !d.allowTools && (len(calls) > 0 || reason == provider.StopToolCalls) {
		return "", errors.New("openai chat returned tool calls when no tools were declared")
	}
	if refused && (reason == provider.StopCompleted || reason == provider.StopToolCalls) {
		return provider.StopRefused, nil
	}
	if reason == provider.StopToolCalls {
		if len(calls) == 0 {
			return "", errors.New("openai chat tool_calls finish without calls")
		}
		seen := make(map[string]bool, len(calls))
		indices := slices.Sorted(maps.Keys(calls))
		// 全部校验通过后再发送任何调用，避免部分调用提前生效。
		for position, index := range indices {
			call := calls[index]
			if position != index || call.ID == "" || call.Name == "" || seen[call.ID] {
				return "", errors.New("openai chat invalid tool index, identity, or duplicate ID")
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
		return "", errors.New("openai chat tool calls conflict with finish_reason")
	}
	return reason, nil
}

func (d decoder) emitChatUsage(raw *json.RawMessage, emit streaming.EmitFunc) error {
	usage := decodeChatUsage(raw)
	if !usage.Reported() {
		return nil
	}
	return emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage})
}

func decodeChatUsage(raw *json.RawMessage) core.Usage {
	var reported chatCompletionUsage
	if !streaming.DecodeUsage(raw, &reported, string(core.ProviderProtocolOpenAIChatCompletions)) {
		return core.Usage{}
	}
	usage := core.Usage{
		InputTokens:  reported.PromptTokens,
		OutputTokens: reported.CompletionTokens,
	}
	if reported.PromptTokensDetails != nil {
		usage.CacheReadInputTokens = reported.PromptTokensDetails.CachedTokens
	}
	validated, ok := streaming.ValidateUsage(usage, string(core.ProviderProtocolOpenAIChatCompletions))
	if !ok {
		return core.Usage{}
	}
	return validated
}

// mapStopReason 将 finish_reason 映射为统一结束语义；空值或未知值返回 StopUnknown。
func mapStopReason(reason string) provider.StopReason {
	switch reason {
	case finishReasonStop:
		return provider.StopCompleted
	case finishReasonToolCalls:
		return provider.StopToolCalls
	case finishReasonLength:
		return provider.StopTruncated
	case finishReasonContentFilter:
		return provider.StopFiltered
	default:
		return provider.StopUnknown
	}
}
