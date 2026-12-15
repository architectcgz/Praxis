package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// decodeResponse 解码非流式 Chat Completions JSON 响应并校验 B4 契约与工具声明边界；
// 统一返回结构化 *core.Error（内嵌上游错归为 ProviderError，其余协议违背归为 ContractError）。
func decodeResponse(data []byte, allowTools bool) (provider.Response, error) {
	fields, err := provider.ParseJSONObject(protocolName, data)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai chat response: %w", err))
	}
	if detail, err := decodeChatErrorEnvelope(fields); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai chat response: %w", err))
	} else if detail != nil {
		return provider.Response{}, classifyChatError(*detail)
	}
	resp, err := decodeCompletionResponse(data, fields, allowTools)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	return resp, nil
}

func decodeCompletionResponse(
	data []byte,
	fields map[string]json.RawMessage,
	allowTools bool,
) (provider.Response, error) {
	if err := provider.ValidateRequiredFields(
		protocolName,
		fields,
		"id",
		"object",
		"created",
		"model",
		"choices",
	); err != nil {
		return provider.Response{}, fmt.Errorf("decode openai chat response: %w", err)
	}
	var raw chatCompletionResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return provider.Response{}, fmt.Errorf("decode openai chat response: %w", err)
	}
	if raw.Object != objectChatCompletion || raw.ID == "" || raw.Model == "" || raw.Created < 0 {
		return provider.Response{}, errors.New("openai chat invalid response identity")
	}
	if len(raw.Choices) != 1 {
		return provider.Response{}, errors.New("openai chat requires exactly one choice")
	}
	choice := raw.Choices[0]
	if choice.Index == nil || *choice.Index != 0 || choice.Message == nil || choice.FinishReason == nil {
		return provider.Response{}, errors.New("openai chat invalid response choice")
	}
	if choice.Message.Role != roleAssistant {
		return provider.Response{}, errors.New("openai chat invalid response message role")
	}

	reason := mapStopReason(*choice.FinishReason)
	if reason == provider.StopUnknown {
		return provider.Response{}, fmt.Errorf("openai chat invalid finish_reason %q", *choice.FinishReason)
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
	if len(blocks) == 0 {
		return provider.Response{}, errors.New("openai chat response completed without content")
	}

	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: reason,
		Usage:      decodeChatUsage(raw.Usage),
	}, nil
}

type chatStreamState struct {
	allowTools bool
	calls      map[int]*provider.ToolCall
	stopReason string
	refused    bool
	usageSeen  bool
	identity   *chatCompletionChunk
}

// Decode 只支持 choice 0；finish_reason 后继续读取 Usage，收到 [DONE] 后按契约释放工具调用。
// 所有非 nil 错误统一返回外层 ctx.Err() 或结构化 *core.Error。
func (d decoder) Decode(
	ctx context.Context,
	reader *streaming.SSEReader,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	state := chatStreamState{
		allowTools: d.allowTools,
		calls:      map[int]*provider.ToolCall{},
	}

	for {
		event, err := reader.Next()
		if err != nil {
			return "", err
		}
		data := strings.TrimSpace(event.Data)
		if event.Type != "" && event.Type != sseEventMessage {
			return "", httpclient.ContractError(errors.New("openai chat unexpected SSE event type"))
		}
		if data == sseDoneMarker {
			reason, err := state.finishStream(emit)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return "", ctxErr
				}
				return "", httpclient.ContractError(err)
			}
			return reason, nil
		}
		chunk, errDetail, err := decodeChunk([]byte(data))
		if err != nil {
			return "", httpclient.ContractError(fmt.Errorf("decode openai chat stream event: %w", err))
		}
		if errDetail != nil {
			return "", classifyChatError(*errDetail)
		}
		if err := state.applyChunk(chunk, emit); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			return "", httpclient.ContractError(err)
		}
	}
}

func (s *chatStreamState) applyChunk(chunk chatCompletionChunk, emit streaming.EmitFunc) error {
	if s.identity == nil {
		s.identity = &chunk
	} else if s.identity.ID != chunk.ID {
		return errors.New("openai chat conflicting chunk identity")
	}
	if s.usageSeen {
		return errors.New("openai chat chunk after final usage")
	}
	if len(chunk.Choices) == 0 {
		if chunk.Usage == nil || s.stopReason == "" {
			return errors.New("openai chat invalid usage chunk order")
		}
		s.usageSeen = true
	} else if chunk.Usage != nil {
		return errors.New("openai chat usage requires empty choices")
	}
	if err := emitChatUsage(chunk.Usage, emit); err != nil {
		return err
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	choice := chunk.Choices[0]
	if s.stopReason != "" {
		return errors.New("openai chat received choice after finish_reason")
	}
	for _, text := range []*string{choice.Delta.Content, choice.Delta.Refusal} {
		if text != nil && *text != "" {
			if err := emit(provider.StreamEvent{Kind: provider.StreamTextDelta, Text: *text}); err != nil {
				return err
			}
		}
	}
	s.refused = s.refused || (choice.Delta.Refusal != nil && *choice.Delta.Refusal != "")
	for _, delta := range choice.Delta.ToolCalls {
		if !s.allowTools {
			return errors.New("openai chat returned tool delta when no tools were declared")
		}
		call := s.calls[*delta.Index]
		if call == nil {
			call = &provider.ToolCall{}
			s.calls[*delta.Index] = call
		}
		if delta.ID != nil {
			if call.ID != "" && call.ID != *delta.ID {
				return errors.New("openai chat conflicting tool ID")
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
		s.stopReason = *choice.FinishReason
	}
	return nil
}

func (s *chatStreamState) finishStream(emit streaming.EmitFunc) (provider.StopReason, error) {
	reason := mapStopReason(s.stopReason)
	if reason == provider.StopUnknown {
		return "", fmt.Errorf("openai chat invalid finish_reason %q", s.stopReason)
	}
	if !s.allowTools && (len(s.calls) > 0 || reason == provider.StopToolCalls) {
		return "", errors.New("openai chat returned tool calls when no tools were declared")
	}
	if s.refused && (reason == provider.StopCompleted || reason == provider.StopToolCalls) {
		return provider.StopRefused, nil
	}
	if reason == provider.StopToolCalls {
		if len(s.calls) == 0 {
			return "", errors.New("openai chat tool_calls finish without calls")
		}
		seen := make(map[string]bool, len(s.calls))
		indices := slices.Sorted(maps.Keys(s.calls))
		// 全部校验通过后再发送任何调用，避免部分调用提前生效。
		for position, index := range indices {
			call := s.calls[index]
			if position != index || call.ID == "" || call.Name == "" || seen[call.ID] {
				return "", errors.New("openai chat invalid tool index, identity, or duplicate ID")
			}
			seen[call.ID] = true
		}
		for _, index := range indices {
			if err := emit(provider.StreamEvent{
				Kind:     provider.StreamToolCall,
				ToolCall: *s.calls[index],
			}); err != nil {
				return "", err
			}
		}
	} else if reason == provider.StopCompleted && len(s.calls) > 0 {
		return "", errors.New("openai chat tool calls conflict with finish_reason")
	}
	return reason, nil
}

func emitChatUsage(raw *json.RawMessage, emit streaming.EmitFunc) error {
	usage := decodeChatUsage(raw)
	if !usage.Reported() {
		return nil
	}
	return emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage})
}

func decodeChatUsage(raw *json.RawMessage) core.Usage {
	var reported chatCompletionUsage
	if !provider.DecodeUsage(raw, &reported, core.ProviderProtocolOpenAIChatCompletions) {
		return core.Usage{}
	}
	usage := core.Usage{
		InputTokens:  reported.PromptTokens,
		OutputTokens: reported.CompletionTokens,
	}
	if reported.PromptTokensDetails != nil {
		usage.CacheReadInputTokens = reported.PromptTokensDetails.CachedTokens
	}
	if !provider.ValidateUsage(usage, core.ProviderProtocolOpenAIChatCompletions) {
		return core.Usage{}
	}
	return usage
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
