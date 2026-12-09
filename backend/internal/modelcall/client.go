// Package modelcall 提供零业务耦合的纯净单次模型请求器（Complete / Stream）、非侵入计时装饰器与通用阶梯退避重试封装。
package modelcall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/provider"
)

// DeltaKind 标识流式实时增量回调的载荷类型（绝不包含协议级 reasoning_state）。
type DeltaKind string

const (
	DeltaText     DeltaKind = "text_delta"
	DeltaThinking DeltaKind = "thinking_delta"
	DeltaToolCall DeltaKind = "tool_call"
)

// Delta 是 Stream 实时推送给调用方的展示与进度增量载荷。
type Delta struct {
	Kind     DeltaKind
	Text     string
	ToolCall provider.ToolCall
}

// Response 是 Complete、Stream 与 Retry 返回的统一模型响应。
// 即使调用返回 error，仍完整保真已收集的部分内容块、耗时、末次用量以及跨重试累计用量与尝试次数。
type Response struct {
	Blocks     []core.ContentBlock
	Text       string
	ToolCalls  []provider.ToolCall
	StopReason provider.StopReason
	Timing     *core.Timing
	Usage      core.Usage
	Attempts   int
	TotalUsage core.UsageTotals
}

// Client 定义纯净的协议中立单次模型请求抽象接口，零重试、零业务事件发射、零历史持久化。
type Client interface {
	Complete(ctx context.Context, req provider.Request) (Response, error)
	Stream(ctx context.Context, req provider.Request, onDelta func(Delta)) (Response, error)
}

type client struct {
	provider provider.Provider
}

// NewClient 构造基于底层协议实现的无状态单次模型请求器，全进程并发安全复用且零计时耦合。
func NewClient(p provider.Provider) Client {
	return client{provider: p}
}

// WithTiming 以非侵入接口装饰器为任意 Client 叠加单调耗时与首次响应耗时测量。
func WithTiming(base Client) Client {
	return timedClient{base: base}
}

type timedClient struct {
	base Client
}

func (c timedClient) Complete(ctx context.Context, req provider.Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	span := platform.StartSpan()
	resp, err := c.base.Complete(ctx, req)
	if err == nil {
		span.FirstResponse()
	}
	if resp.Attempts > 0 || err == nil {
		resp.Timing = span.End()
	}
	return resp, err
}

func (c timedClient) Stream(
	ctx context.Context,
	req provider.Request,
	onDelta func(Delta),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	span := platform.StartSpan()
	resp, err := c.base.Stream(ctx, req, func(delta Delta) {
		span.FirstResponse()
		if onDelta != nil {
			onDelta(delta)
		}
	})
	if resp.Attempts > 0 || err == nil {
		resp.Timing = span.End()
	}
	return resp, err
}

// Complete 执行单次非流式模型 JSON 请求，直接透传协议层解码后的有序内容块。
func (c client) Complete(ctx context.Context, req provider.Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	raw, err := c.provider.Complete(ctx, req)

	var totalUsage core.UsageTotals
	totalUsage.Add(raw.Usage)
	return Response{
		Blocks:     raw.Blocks,
		Text:       raw.Text,
		ToolCalls:  raw.ToolCalls,
		StopReason: raw.StopReason,
		Usage:      raw.Usage,
		Attempts:   1,
		TotalUsage: totalUsage,
	}, err
}

// Stream 执行单次流式 SSE 模型请求，实时回调展示增量并按 OutputIndex 保序组装完整响应块。
// 发生流错误或取消时排空底层事件通道以回收连接，并在返回值中保真已收集的部分块与用量。
func (c client) Stream(
	ctx context.Context,
	req provider.Request,
	onDelta func(Delta),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	events, err := c.provider.Stream(streamCtx, req)
	if err != nil {
		return Response{Attempts: 1}, err
	}
	if events == nil {
		return Response{Attempts: 1}, core.NewError(
			core.ErrExecutionContractError,
			nil,
			errors.New("provider returned a nil stream"),
		)
	}
	defer func() {
		cancel()
		for range events {
		}
	}()

	var (
		parts []collectedPart
		usage core.Usage
	)
	for {
		var (
			event provider.StreamEvent
			ok    bool
		)
		select {
		case <-ctx.Done():
			return assembleStreamResponse(parts, usage, ""), ctx.Err()
		case event, ok = <-events:
			if !ok {
				if ctx.Err() != nil {
					return assembleStreamResponse(parts, usage, ""), ctx.Err()
				}
				return assembleStreamResponse(parts, usage, ""), core.NewError(
					core.ErrExecutionProviderError,
					nil,
					fmt.Errorf("provider stream ended before a terminal event: %w", io.ErrUnexpectedEOF),
				)
			}
		}

		switch event.Kind {
		case provider.StreamTextDelta:
			if event.Text == "" {
				continue
			}
			parts = appendTextPart(parts, core.ContentBlockText, event.Text, makeOutputSlot(event.OutputIndex))
			if onDelta != nil {
				onDelta(Delta{
					Kind: DeltaText,
					Text: event.Text,
				})
			}

		case provider.StreamThinkingDelta:
			if event.Text == "" {
				continue
			}
			parts = appendTextPart(parts, core.ContentBlockThinking, event.Text, makeOutputSlot(event.OutputIndex))
			if onDelta != nil {
				onDelta(Delta{
					Kind: DeltaThinking,
					Text: event.Text,
				})
			}

		case provider.StreamToolCall:
			parts = append(parts, collectedPart{
				kind:     core.ContentBlockToolCall,
				toolCall: event.ToolCall,
				slot:     makeOutputSlot(event.OutputIndex),
			})
			if onDelta != nil {
				onDelta(Delta{
					Kind:     DeltaToolCall,
					ToolCall: event.ToolCall,
				})
			}

		case provider.StreamReasoningState:
			if event.ReasoningState == nil {
				return assembleStreamResponse(parts, usage, ""), core.NewError(
					core.ErrExecutionContractError,
					nil,
					errors.New("provider emitted empty reasoning state"),
				)
			}
			parts = append(parts, collectedPart{
				kind:  core.ContentBlockReasoningState,
				state: event.ReasoningState,
				slot:  makeOutputSlot(event.OutputIndex),
			})

		case provider.StreamUsage:
			usage = mergeUsage(usage, event.Usage)

		case provider.StreamComplete:
			if orderErr := validateOutputOrder(parts); orderErr != nil {
				return assembleStreamResponse(parts, usage, event.StopReason), orderErr
			}
			return assembleStreamResponse(parts, usage, event.StopReason), nil

		case provider.StreamError:
			streamErr := event.Err
			if streamErr == nil {
				streamErr = core.NewError(core.ErrExecutionProviderError, nil, errors.New("provider stream failed"))
			}
			return assembleStreamResponse(parts, usage, ""), streamErr

		default:
			return assembleStreamResponse(parts, usage, ""), core.NewError(
				core.ErrExecutionContractError,
				nil,
				fmt.Errorf("provider stream emitted unknown event kind %q", event.Kind),
			)
		}
	}
}

type outputSlot struct {
	set   bool
	index int
}

func makeOutputSlot(raw *int) outputSlot {
	if raw == nil {
		return outputSlot{}
	}
	return outputSlot{set: true, index: *raw}
}

type collectedPart struct {
	kind     core.ContentBlockKind
	text     *strings.Builder
	state    *core.ReasoningState
	toolCall provider.ToolCall
	slot     outputSlot
}

func appendTextPart(
	parts []collectedPart,
	kind core.ContentBlockKind,
	text string,
	slot outputSlot,
) []collectedPart {
	if last := len(parts) - 1; last >= 0 && parts[last].kind == kind && parts[last].slot == slot {
		parts[last].text.WriteString(text)
		return parts
	}
	var buf strings.Builder
	buf.WriteString(text)
	return append(parts, collectedPart{
		kind: kind,
		text: &buf,
		slot: slot,
	})
}

func validateOutputOrder(parts []collectedPart) error {
	if len(parts) == 0 {
		return nil
	}
	indexed := parts[0].slot.set
	for _, part := range parts {
		if part.slot.set != indexed || (part.slot.set && part.slot.index < 0) {
			return core.NewError(
				core.ErrExecutionContractError,
				nil,
				errors.New("provider emitted inconsistent output ordering"),
			)
		}
	}
	return nil
}

func assembleStreamResponse(
	parts []collectedPart,
	usage core.Usage,
	stopReason provider.StopReason,
) Response {
	if len(parts) > 1 && allPartsIndexed(parts) {
		slices.SortStableFunc(parts, func(left, right collectedPart) int {
			return cmp.Compare(left.slot.index, right.slot.index)
		})
	}

	blocks := make([]core.ContentBlock, 0, len(parts))
	var (
		textBuf     strings.Builder
		toolCalls   []provider.ToolCall
		lastKind    core.ContentBlockKind
		lastSlot    outputSlot
		hasLastPart bool
	)
	for _, part := range parts {
		switch part.kind {
		case core.ContentBlockText:
			text := part.text.String()
			if text == "" {
				continue
			}
			textBuf.WriteString(text)
			if hasLastPart && lastKind == core.ContentBlockText && lastSlot == part.slot {
				blocks[len(blocks)-1].Text += text
				continue
			}
			blocks = append(blocks, core.NewTextBlock(text))

		case core.ContentBlockThinking:
			text := part.text.String()
			if text == "" {
				continue
			}
			if hasLastPart && lastKind == core.ContentBlockThinking && lastSlot == part.slot {
				blocks[len(blocks)-1].Text += text
				continue
			}
			blocks = append(blocks, core.NewThinkingBlock(text))

		case core.ContentBlockReasoningState:
			blocks = append(blocks, core.NewReasoningStateBlock(part.state))

		case core.ContentBlockToolCall:
			blocks = append(blocks, core.NewToolCallBlock(
				part.toolCall.ID,
				part.toolCall.Name,
				part.toolCall.Arguments,
			))
			toolCalls = append(toolCalls, part.toolCall)
		}
		lastKind = part.kind
		lastSlot = part.slot
		hasLastPart = true
	}

	var totalUsage core.UsageTotals
	totalUsage.Add(usage)
	return Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: stopReason,
		Usage:      usage,
		Attempts:   1,
		TotalUsage: totalUsage,
	}
}

func allPartsIndexed(parts []collectedPart) bool {
	for _, part := range parts {
		if !part.slot.set {
			return false
		}
	}
	return true
}

func mergeUsage(dst, delta core.Usage) core.Usage {
	if delta.InputTokens != nil {
		dst.InputTokens = delta.InputTokens
	}
	if delta.OutputTokens != nil {
		dst.OutputTokens = delta.OutputTokens
	}
	if delta.CacheReadInputTokens != nil {
		dst.CacheReadInputTokens = delta.CacheReadInputTokens
	}
	if delta.CacheCreationInputTokens != nil {
		dst.CacheCreationInputTokens = delta.CacheCreationInputTokens
	}
	return dst
}
