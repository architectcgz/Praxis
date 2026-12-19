package anthropicmessages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
)

type usageCounts struct {
	inputTokens              *int64
	outputTokens             *int64
	cacheReadInputTokens     *int64
	cacheCreationInputTokens *int64
}

// decodeResponse 解码非流式 Anthropic Messages 响应并校验 B4 契约与工具声明边界。
func decodeResponse(
	msg *anthropic.Message,
	target core.ModelConfig,
	allowTools bool,
) (provider.Response, error) {
	if msg == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("anthropic returned empty message"))
	}
	decoded, err := decodeMessage(msg, target, allowTools)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	return decoded, nil
}

func decodeMessage(
	msg *anthropic.Message,
	target core.ModelConfig,
	allowTools bool,
) (provider.Response, error) {
	reason, err := validateMessage(msg, allowTools)
	if err != nil {
		return provider.Response{}, err
	}

	normalFinish := isNormalFinish(reason)
	var (
		blocks    = make([]core.ContentBlock, 0)
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
	)
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				textBuf.WriteString(block.Text)
				blocks = append(blocks, core.NewTextBlock(block.Text))
			}

		case "thinking":
			if block.Thinking != "" {
				blocks = append(blocks, core.NewThinkingBlock(block.Thinking))
			}
			if normalFinish {
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    target.ModelID,
					Payload:    json.RawMessage(block.RawJSON()),
				}))
			}

		case "redacted_thinking":
			if normalFinish {
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    target.ModelID,
					Payload:    json.RawMessage(block.RawJSON()),
				}))
			}

		case "tool_use":
			if normalFinish {
				args := string(block.Input)
				toolCalls = append(toolCalls, provider.ToolCall{
					ID:        block.ID,
					Name:      block.Name,
					Arguments: args,
				})
				blocks = append(blocks, core.NewToolCallBlock(block.ID, block.Name, args))
			}
		}
	}

	var counts usageCounts
	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: reason,
		Usage:      counts.applyMessageUsage(msg.Usage),
	}, nil
}

// decodeStream 使用官方 SDK Message.Accumulate 累加完整消息并保留 RawJSON，实时发射正文/思考增量，
// 在 message_stop 校验通过后按块顺序释放推理续传状态与完整工具调用。
func decodeStream(
	ctx context.Context,
	stream *ssestream.Stream[anthropic.MessageStreamEventUnion],
	target core.ModelConfig,
	allowTools bool,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	var (
		acc          anthropic.Message
		counts       usageCounts
		toolInputs   = make(map[int]string)
		hasToolDelta = make(map[int]bool)
	)

	for stream.Next() {
		event := stream.Current()
		if err := acc.Accumulate(event); err != nil {
			return "", httpclient.ContractError(fmt.Errorf("accumulate anthropic stream event: %w", err))
		}

		switch event.Type {
		case "message_start":
			if usage := counts.applyMessageUsage(event.Message.Usage); usage.Reported() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

		case "content_block_start":
			index := int(event.Index)
			switch event.ContentBlock.Type {
			case "text":
				if event.ContentBlock.Text != "" {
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
					return "", httpclient.ContractError(
						errors.New("anthropic returned tool_use when no tools were declared"),
					)
				}
				if index < len(acc.Content) {
					toolInputs[index] = string(acc.Content[index].Input)
				}
			}

		case "content_block_delta":
			index := int(event.Index)
			switch event.Delta.Type {
			case "text_delta":
				if event.Delta.Text != "" {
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
					// 独立累积原始 JSON 分片，确保模型返回非法参数文本时原样交由工具准备边界校验。
					if !hasToolDelta[index] {
						toolInputs[index] = ""
						hasToolDelta[index] = true
					}
					toolInputs[index] += event.Delta.PartialJSON
				}
			}

		case "message_delta":
			if usage := counts.applyDeltaUsage(event.Usage); usage.Reported() {
				if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
					return "", err
				}
			}

		case "message_stop":
			return finishStream(&acc, target, allowTools, toolInputs, emit)
		}
	}

	if err := stream.Err(); err != nil {
		return "", streamReadError(ctx, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	return "", httpclient.ProviderError(nil, true, errors.New("anthropic stream ended before message_stop"))
}

func finishStream(
	acc *anthropic.Message,
	target core.ModelConfig,
	allowTools bool,
	toolInputs map[int]string,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	reason, err := validateMessage(acc, allowTools)
	if err != nil {
		return "", httpclient.ContractError(err)
	}
	if !isNormalFinish(reason) {
		return reason, nil
	}

	// 所有块、签名与终态校验通过后，按原始块序号发送推理续传状态与工具调用。
	for i, block := range acc.Content {
		index := i
		switch block.Type {
		case "thinking", "redacted_thinking":
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamReasoningState,
				ReasoningState: &core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    target.ModelID,
					Payload:    json.RawMessage(block.RawJSON()),
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		case "tool_use":
			args, ok := toolInputs[index]
			if !ok {
				args = string(block.Input)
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
	return reason, nil
}

// validateMessage 统一校验非流式与流式终态消息的停止原因、推理签名/体积上限及工具声明一致性。
func validateMessage(msg *anthropic.Message, allowTools bool) (provider.StopReason, error) {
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
			if normalFinish {
				if block.Signature == "" {
					return "", errors.New("anthropic thinking block missing signature")
				}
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
	if normalFinish && (((reason == provider.StopCompleted || reason == provider.StopSequence) && toolCount != 0) ||
		(reason == provider.StopToolCalls && toolCount == 0)) {
		return "", errors.New("anthropic tool blocks conflict with stop_reason")
	}
	return reason, nil
}

func (c *usageCounts) applyMessageUsage(usage anthropic.Usage) core.Usage {
	next := *c
	if usage.JSON.InputTokens.Valid() {
		v := usage.InputTokens
		next.inputTokens = &v
	}
	if usage.JSON.OutputTokens.Valid() {
		v := usage.OutputTokens
		next.outputTokens = &v
	}
	if usage.JSON.CacheReadInputTokens.Valid() {
		v := usage.CacheReadInputTokens
		next.cacheReadInputTokens = &v
	}
	if usage.JSON.CacheCreationInputTokens.Valid() {
		v := usage.CacheCreationInputTokens
		next.cacheCreationInputTokens = &v
	}
	normalized, ok := next.normalize()
	if !ok {
		return core.Usage{}
	}
	*c = next
	return normalized
}

func (c *usageCounts) applyDeltaUsage(usage anthropic.MessageDeltaUsage) core.Usage {
	next := *c
	if usage.JSON.InputTokens.Valid() {
		v := usage.InputTokens
		next.inputTokens = &v
	}
	if usage.JSON.OutputTokens.Valid() {
		v := usage.OutputTokens
		next.outputTokens = &v
	}
	if usage.JSON.CacheReadInputTokens.Valid() {
		v := usage.CacheReadInputTokens
		next.cacheReadInputTokens = &v
	}
	if usage.JSON.CacheCreationInputTokens.Valid() {
		v := usage.CacheCreationInputTokens
		next.cacheCreationInputTokens = &v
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
		InputTokens:              c.inputTokens,
		OutputTokens:             c.outputTokens,
		CacheReadInputTokens:     c.cacheReadInputTokens,
		CacheCreationInputTokens: c.cacheCreationInputTokens,
	}
	if !provider.ValidateUsage(raw, core.ProviderProtocolAnthropicMessages) {
		return core.Usage{}, false
	}
	// Anthropic 的 input_tokens 不含缓存读写部分，统一归一化为总输入 token 口径。
	var totalInput *int64
	if raw.InputTokens != nil {
		total := *raw.InputTokens
		for _, count := range []*int64{raw.CacheReadInputTokens, raw.CacheCreationInputTokens} {
			if count != nil {
				total += *count
			}
		}
		totalInput = &total
	}
	return core.Usage{
		InputTokens:              totalInput,
		OutputTokens:             raw.OutputTokens,
		CacheReadInputTokens:     raw.CacheReadInputTokens,
		CacheCreationInputTokens: raw.CacheCreationInputTokens,
	}, true
}

func isNormalFinish(reason provider.StopReason) bool {
	return reason == provider.StopCompleted ||
		reason == provider.StopSequence ||
		reason == provider.StopToolCalls
}

// mapStopReason 保留截断、拒绝与自定义停止序列的独立语义。
func mapStopReason(reason anthropic.StopReason) provider.StopReason {
	switch reason {
	case anthropic.StopReasonEndTurn:
		return provider.StopCompleted
	case anthropic.StopReasonToolUse:
		return provider.StopToolCalls
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		return provider.StopTruncated
	case anthropic.StopReasonPauseTurn:
		return provider.StopPaused
	case anthropic.StopReasonRefusal:
		return provider.StopRefused
	case anthropic.StopReasonStopSequence:
		return provider.StopSequence
	default:
		return provider.StopUnknown
	}
}

// streamReadError 处理 SSE 读流阶段错误：优先透传外层取消，其次转换流内嵌 error 事件，其余按断流超时或坏帧归类。
func streamReadError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*anthropic.Error](err); ok {
		return sseError(apiErr)
	}
	return httpclient.NonAPIError(ctx, err)
}

func sseError(apiErr *anthropic.Error) error {
	errType := string(apiErr.Type())
	retryable := httpclient.IsRetryableErrorCode(errType) ||
		httpclient.IsRetryableErrorCode(string(apiErr.ErrorCode()))
	detail := httpclient.SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = httpclient.SanitizeErrorText(apiErr.RawJSON())
	}
	if errType != "" {
		return httpclient.ProviderError(
			nil,
			retryable,
			fmt.Errorf("anthropic upstream error (%s): %s", errType, detail),
		)
	}
	return httpclient.ProviderError(
		nil,
		retryable,
		fmt.Errorf("anthropic upstream error: %s", detail),
	)
}
