package anthropicmessages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
)

type decoder struct {
	target     core.ModelConfig
	allowTools bool
}

type contentBlockState struct {
	Block            contentBlock
	Raw              map[string]json.RawMessage
	Arguments        string
	HasArgumentDelta bool
	Signed           bool
	Closed           bool
	ReasoningState   *core.ReasoningState
}

// decodeResponse 解码非流式 Anthropic Messages JSON 响应并校验 B4 契约与工具声明边界。
func decodeResponse(
	data []byte,
	target core.ModelConfig,
	allowTools bool,
) (provider.Response, error) {
	fields, err := parseJSONObject(data)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode anthropic response: %w", err))
	}
	if err := validateRequiredFields(fields, "type"); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode anthropic response: %w", err))
	}
	var bodyType string
	if err := json.Unmarshal(fields["type"], &bodyType); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode anthropic response: %w", err))
	}
	if bodyType == eventError {
		if err := validateRequiredFields(fields, "error"); err != nil {
			return provider.Response{}, httpclient.ContractError(err)
		}
		var errBody errorEvent
		if err := json.Unmarshal(data, &errBody); err != nil {
			return provider.Response{}, httpclient.ContractError(err)
		}
		return provider.Response{}, classifyAnthropicError(errBody.Error.Type, errBody.Error.Message)
	}

	var snapshot messageSnapshot
	if err := snapshot.decodeWithFields(data, fields); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode anthropic message: %w", err))
	}
	if snapshot.StopReason == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("anthropic message missing stop_reason"))
	}
	stopReason := *snapshot.StopReason
	reason := mapStopReason(stopReason)
	if reason == provider.StopUnknown {
		return provider.Response{}, httpclient.ContractError(
			fmt.Errorf("anthropic invalid stop_reason %q", stopReason),
		)
	}
	if (stopReason == stopReasonStopSequence) != (snapshot.StopSequence != nil) {
		return provider.Response{}, httpclient.ContractError(errors.New("anthropic inconsistent stop_sequence"))
	}

	var usage core.Usage
	var reported tokenCounts
	if streaming.DecodeUsage(snapshot.Usage, &reported, string(core.ProviderProtocolAnthropicMessages)) &&
		validateTokenCounts(reported) {
		usage = normalizeMessageUsage(reported)
	}

	normalFinish := reason == provider.StopCompleted ||
		reason == provider.StopSequence ||
		reason == provider.StopToolCalls

	var (
		blocks    []core.ContentBlock
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
		seenTools = make(map[string]bool)
		toolCount int
	)
	for _, union := range snapshot.Content {
		switch block := union.Value.(type) {
		case *textBlock:
			if block.Text != "" {
				textBuf.WriteString(block.Text)
				blocks = append(blocks, core.NewTextBlock(block.Text))
			}
		case *thinkingBlock:
			if normalFinish && block.Signature == "" {
				return provider.Response{}, httpclient.ContractError(
					errors.New("anthropic thinking block missing signature"),
				)
			}
			if block.Thinking != "" {
				blocks = append(blocks, core.NewThinkingBlock(block.Thinking))
			}
			if normalFinish {
				payload, err := json.Marshal(union.Raw)
				if err != nil {
					return provider.Response{}, httpclient.ContractError(err)
				}
				if len(payload) > core.MaxReasoningStateBytes {
					return provider.Response{}, httpclient.ContractError(
						errors.New("anthropic reasoning state payload exceeds size limit"),
					)
				}
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    target.ModelID,
					Payload:    payload,
				}))
			}
		case *redactedThinkingBlock:
			if normalFinish {
				payload, err := json.Marshal(union.Raw)
				if err != nil {
					return provider.Response{}, httpclient.ContractError(err)
				}
				if len(payload) > core.MaxReasoningStateBytes {
					return provider.Response{}, httpclient.ContractError(
						errors.New("anthropic reasoning state payload exceeds size limit"),
					)
				}
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    target.ModelID,
					Payload:    payload,
				}))
			}
		case *toolUseBlock:
			if !allowTools {
				return provider.Response{}, httpclient.ContractError(
					errors.New("anthropic returned tool_use when no tools were declared"),
				)
			}
			if seenTools[block.ID] {
				return provider.Response{}, httpclient.ContractError(errors.New("anthropic duplicate tool_use ID"))
			}
			seenTools[block.ID] = true
			toolCount++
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

	if !allowTools && reason == provider.StopToolCalls {
		return provider.Response{}, httpclient.ContractError(
			errors.New("anthropic returned tool_use stop_reason when no tools were declared"),
		)
	}
	if normalFinish && ((reason == provider.StopCompleted || reason == provider.StopSequence) && toolCount != 0 ||
		reason == provider.StopToolCalls && toolCount == 0) {
		return provider.Response{}, httpclient.ContractError(
			errors.New("anthropic tool blocks conflict with stop_reason"),
		)
	}
	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: reason,
		Usage:      usage,
	}, nil
}

// Decode 按事件、Content Block 和 Delta 三层类型分派；推理状态与工具调用在 message_stop 后统一释放。
func (d decoder) Decode(
	ctx context.Context,
	reader *streaming.SSEReader,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	blocks := map[int]*contentBlockState{}
	started, ending, stopReason := false, false, ""
	var usage tokenCounts

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sse, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return "", streaming.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		event, err := decodeMessageEvent([]byte(sse.Data))
		if err != nil {
			return "", fmt.Errorf("decode anthropic stream event: %w", err)
		}
		if sse.Type != "" && sse.Type != event.eventType() {
			return "", errors.New("anthropic event type mismatch")
		}

		switch e := event.(type) {
		case *pingEvent, *messageEventHeader:
			continue
		case *errorEvent:
			return "", classifyAnthropicError(e.Error.Type, e.Error.Message)
		case *messageStartEvent:
			if started || len(e.Message.Content) != 0 || e.Message.StopReason != nil || e.Message.StopSequence != nil {
				return "", errors.New("anthropic invalid or duplicate message_start")
			}
			started = true
			usage, err = d.updateMessageUsage(usage, e.Message.Usage, emit)
			if err != nil {
				return "", err
			}
		case *contentBlockStartEvent:
			if !started || ending || *e.Index != len(blocks) || blocks[*e.Index] != nil {
				return "", errors.New("anthropic invalid or duplicate block start")
			}
			index := *e.Index
			state := &contentBlockState{
				Block: e.ContentBlock.Value,
				Raw:   e.ContentBlock.Raw,
			}
			text, kind := "", provider.StreamTextDelta
			switch block := state.Block.(type) {
			case *textBlock:
				text = block.Text
			case *thinkingBlock:
				text, kind, state.Signed = block.Thinking, provider.StreamThinkingDelta, block.Signature != ""
			case *toolUseBlock:
				if !d.allowTools {
					return "", errors.New("anthropic returned tool_use when no tools were declared")
				}
				state.Arguments = string(block.Input)
			}
			if text != "" {
				if err := emit(provider.StreamEvent{
					Kind:        kind,
					Text:        text,
					OutputIndex: &index,
				}); err != nil {
					return "", err
				}
			}
			blocks[index] = state
		case *contentBlockDeltaEvent:
			state, index, err := activeContentBlock(blocks, e.Index)
			if err != nil {
				return "", err
			}
			if ending {
				return "", errors.New("anthropic content delta after message_delta")
			}
			text, kind := "", provider.StreamTextDelta
			switch delta := e.Delta.Value.(type) {
			case *textDelta:
				block, ok := state.Block.(*textBlock)
				if !ok {
					return "", errors.New("anthropic text delta targets wrong block")
				}
				block.Text += delta.Text
				text = delta.Text
			case *thinkingDelta:
				block, ok := state.Block.(*thinkingBlock)
				if !ok || state.Signed {
					return "", errors.New("anthropic thinking delta targets wrong or signed block")
				}
				block.Thinking += delta.Thinking
				text, kind = delta.Thinking, provider.StreamThinkingDelta
			case *signatureDelta:
				block, ok := state.Block.(*thinkingBlock)
				if !ok {
					return "", errors.New("anthropic signature delta targets wrong block")
				}
				block.Signature += delta.Signature
				state.Signed = true
			case *inputJSONDelta:
				block, ok := state.Block.(*toolUseBlock)
				if !ok {
					return "", errors.New("anthropic input delta targets wrong block")
				}
				if delta.PartialJSON == "" {
					continue
				}
				if !state.HasArgumentDelta {
					// 官方 start 的空对象仅作占位，收到首个非空分片时清空占位再拼接。
					var initial map[string]json.RawMessage
					if json.Unmarshal(block.Input, &initial) != nil || initial == nil || len(initial) != 0 {
						return "", errors.New("anthropic input delta has conflicting initial input")
					}
					state.Arguments, state.HasArgumentDelta = "", true
				}
				state.Arguments += delta.PartialJSON
			case *citationsDelta:
				if _, ok := state.Block.(*textBlock); !ok {
					return "", errors.New("anthropic citation delta targets wrong block")
				}
			default:
				return "", errors.New("anthropic unsupported content delta")
			}
			if text != "" {
				if err := emit(provider.StreamEvent{
					Kind:        kind,
					Text:        text,
					OutputIndex: &index,
				}); err != nil {
					return "", err
				}
			}
		case *contentBlockStopEvent:
			state, _, err := activeContentBlock(blocks, e.Index)
			if err != nil {
				return "", err
			}
			if ending {
				return "", errors.New("anthropic block stop after message_delta")
			}
			if block, ok := state.Block.(*thinkingBlock); ok {
				state.Raw[blockTypeThinking], _ = json.Marshal(block.Thinking)
				state.Raw["signature"], _ = json.Marshal(block.Signature)
			}
			if state.Block.blockType() == blockTypeThinking ||
				state.Block.blockType() == blockTypeRedactedThinking {
				payload, err := json.Marshal(state.Raw)
				if err != nil {
					return "", err
				}
				if len(payload) > core.MaxReasoningStateBytes {
					return "", errors.New("anthropic reasoning state payload exceeds size limit")
				}
				state.ReasoningState = &core.ReasoningState{
					ProviderID: d.target.ProviderID,
					Protocol:   core.ProviderProtocolAnthropicMessages,
					ModelID:    d.target.ModelID,
					Payload:    payload,
				}
			}
			state.Closed = true
		case *messageDeltaEvent:
			if !started {
				return "", errors.New("anthropic message_delta before message_start")
			}
			for _, block := range blocks {
				if !block.Closed {
					return "", errors.New("anthropic message_delta before block stop")
				}
			}
			ending = true
			if e.Delta.StopReason != nil {
				if stopReason != "" || mapStopReason(*e.Delta.StopReason) == provider.StopUnknown {
					return "", errors.New("anthropic duplicate or invalid stop_reason")
				}
				stopReason = *e.Delta.StopReason
				if (stopReason == stopReasonStopSequence) != (e.Delta.StopSequence != nil) {
					return "", errors.New("anthropic inconsistent stop_sequence")
				}
			} else if e.Delta.StopSequence != nil {
				return "", errors.New("anthropic stop_sequence without stop_reason")
			}
			usage, err = d.updateMessageUsage(usage, e.Usage, emit)
			if err != nil {
				return "", err
			}
		case *messageStopEvent:
			if !started || !ending {
				return "", errors.New("anthropic message_stop before message_delta")
			}
			return d.finishStream(stopReason, blocks, emit)
		}
	}
}

func (d decoder) finishStream(
	stopReason string,
	blocks map[int]*contentBlockState,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	reason := mapStopReason(stopReason)
	if reason == provider.StopUnknown {
		return "", fmt.Errorf("anthropic invalid stop_reason %q", stopReason)
	}
	for index := range len(blocks) {
		if blocks[index] == nil || !blocks[index].Closed {
			return "", errors.New("anthropic missing or unclosed content block")
		}
	}
	if !d.allowTools && reason == provider.StopToolCalls {
		return "", errors.New("anthropic returned tool_use stop_reason when no tools were declared")
	}
	if reason != provider.StopCompleted && reason != provider.StopSequence && reason != provider.StopToolCalls {
		return reason, nil
	}
	seen, toolCount := map[string]bool{}, 0
	for index := range len(blocks) {
		state := blocks[index]
		switch block := state.Block.(type) {
		case *thinkingBlock:
			if block.Signature == "" {
				return "", errors.New("anthropic thinking block missing signature")
			}
		case *toolUseBlock:
			if seen[block.ID] {
				return "", errors.New("anthropic duplicate tool_use ID")
			}
			seen[block.ID] = true
			toolCount++
		}
	}
	if ((reason == provider.StopCompleted || reason == provider.StopSequence) && toolCount != 0) ||
		(reason == provider.StopToolCalls && toolCount == 0) {
		return "", errors.New("anthropic tool blocks conflict with stop_reason")
	}
	// 所有块、签名与终态校验通过后，再按顺序发送推理状态与工具调用。
	for index := range len(blocks) {
		state := blocks[index]
		if state.ReasoningState != nil {
			if err := emit(provider.StreamEvent{
				Kind:           provider.StreamReasoningState,
				ReasoningState: state.ReasoningState,
				OutputIndex:    &index,
			}); err != nil {
				return "", err
			}
		}
		if block, ok := state.Block.(*toolUseBlock); ok {
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamToolCall,
				ToolCall: provider.ToolCall{
					ID:        block.ID,
					Name:      block.Name,
					Arguments: state.Arguments,
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		}
	}
	return reason, nil
}

func activeContentBlock(blocks map[int]*contentBlockState, index *int) (*contentBlockState, int, error) {
	if index == nil || *index < 0 || blocks[*index] == nil || blocks[*index].Closed {
		return nil, 0, errors.New("anthropic event references missing or closed block")
	}
	return blocks[*index], *index, nil
}

// updateMessageUsage 合并协议分批上报的用量计数；未提供的分项沿用此前值。
func (d decoder) updateMessageUsage(
	previous tokenCounts,
	raw *json.RawMessage,
	emit streaming.EmitFunc,
) (tokenCounts, error) {
	var delta tokenCounts
	if !streaming.DecodeUsage(raw, &delta, string(core.ProviderProtocolAnthropicMessages)) ||
		!validateTokenCounts(delta) {
		return previous, nil
	}
	next := previous
	if delta.InputTokens != nil {
		next.InputTokens = delta.InputTokens
	}
	if delta.OutputTokens != nil {
		next.OutputTokens = delta.OutputTokens
	}
	if delta.CacheReadInputTokens != nil {
		next.CacheReadInputTokens = delta.CacheReadInputTokens
	}
	if delta.CacheCreationInputTokens != nil {
		next.CacheCreationInputTokens = delta.CacheCreationInputTokens
	}
	usage := normalizeMessageUsage(next)
	if !usage.Reported() {
		return next, nil
	}
	if err := emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage}); err != nil {
		return previous, err
	}
	return next, nil
}

func validateTokenCounts(counts tokenCounts) bool {
	_, ok := streaming.ValidateUsage(
		core.Usage{
			InputTokens:              counts.InputTokens,
			OutputTokens:             counts.OutputTokens,
			CacheReadInputTokens:     counts.CacheReadInputTokens,
			CacheCreationInputTokens: counts.CacheCreationInputTokens,
		},
		string(core.ProviderProtocolAnthropicMessages),
	)
	return ok
}

func normalizeMessageUsage(reported tokenCounts) core.Usage {
	var input *int64
	if reported.InputTokens != nil {
		total := *reported.InputTokens
		for _, count := range []*int64{reported.CacheReadInputTokens, reported.CacheCreationInputTokens} {
			if count != nil {
				total += *count
			}
		}
		input = &total
	}
	return core.Usage{
		InputTokens:              input,
		OutputTokens:             reported.OutputTokens,
		CacheReadInputTokens:     reported.CacheReadInputTokens,
		CacheCreationInputTokens: reported.CacheCreationInputTokens,
	}
}

// mapStopReason 保留截断、拒绝与自定义停止序列的独立语义。
func mapStopReason(reason string) provider.StopReason {
	switch reason {
	case stopReasonEndTurn:
		return provider.StopCompleted
	case stopReasonToolUse:
		return provider.StopToolCalls
	case stopReasonMaxTokens, stopReasonModelContextWindowExceeded:
		return provider.StopTruncated
	case stopReasonPauseTurn:
		return provider.StopPaused
	case stopReasonRefusal:
		return provider.StopRefused
	case stopReasonStopSequence:
		return provider.StopSequence
	default:
		return provider.StopUnknown
	}
}
