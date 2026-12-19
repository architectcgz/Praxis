// Package modelcall 提供零业务耦合的单次模型请求器、计时装饰器与带抖动和 Retry-After 支持的重试封装。
package modelcall

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
// 失败路径仍保真已收集的部分内容块、推理状态、耗时与累计用量。
type Response struct {
	Blocks              []core.ContentBlock
	Text                string
	ToolCalls           []provider.ToolCall
	ReasoningState      *core.ReasoningState
	StopReason          provider.StopReason
	Timings             core.Timings
	Usage               core.Usage
	Attempts            int
	TotalUsage          core.Usage
	EmittedVisibleDelta bool
}

// Client 定义协议中立单次模型请求抽象接口，零重试、零业务事件发射、零持久化耦合。
type Client interface {
	Complete(ctx context.Context, req provider.Request) (Response, error)
	Stream(ctx context.Context, req provider.Request, onDelta func(Delta)) (Response, error)
}

type client struct {
	provider provider.Provider
}

// NewClient 构造基于底层协议实现的无状态单次模型请求器，并发安全复用。
func NewClient(p provider.Provider) Client {
	return client{provider: p}
}

// WithTiming 以非侵入装饰器为任意 Client 叠加单调首字延迟（TTFT）与总耗时测量。
func WithTiming(base Client) Client {
	return timedClient{base: base}
}

type timedClient struct {
	base Client
}

func (c timedClient) Complete(ctx context.Context, req provider.Request) (Response, error) {
	span := platform.StartSpan()
	resp, err := c.base.Complete(ctx, req)
	if err == nil {
		span.FirstResponse()
	}
	if resp.Attempts > 0 || err == nil {
		resp.Timings = span.End()
	}
	return resp, err
}

func (c timedClient) Stream(
	ctx context.Context,
	req provider.Request,
	onDelta func(Delta),
) (Response, error) {
	span := platform.StartSpan()
	resp, err := c.base.Stream(ctx, req, func(delta Delta) {
		span.FirstResponse()
		if onDelta != nil {
			onDelta(delta)
		}
	})
	if resp.Attempts > 0 || err == nil {
		resp.Timings = span.End()
	}
	return resp, err
}

// Complete 执行单次非流式模型 JSON 请求，直接返回协议层解码结果。
func (c client) Complete(ctx context.Context, req provider.Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, wrapAppError(err)
	}
	raw, err := c.provider.Complete(ctx, req)
	return Response{
		Blocks:         raw.Blocks,
		Text:           raw.Text,
		ToolCalls:      raw.ToolCalls,
		ReasoningState: raw.ReasoningState,
		StopReason:     raw.StopReason,
		Usage:          raw.Usage,
		Attempts:       1,
		TotalUsage:     raw.Usage,
	}, wrapAppError(err)
}

// Stream 执行单次流式 SSE 模型请求，实时回调展示增量并按 OutputIndex 保序组装完整响应块。
func (c client) Stream(
	ctx context.Context,
	req provider.Request,
	onDelta func(Delta),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, wrapAppError(err)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	events, err := c.provider.Stream(streamCtx, req)
	if err != nil {
		return Response{Attempts: 1}, wrapAppError(err)
	}
	defer func() {
		cancel()
		for range events {
		}
	}()

	var (
		parts          []collectedPart
		usage          core.Usage
		reasoningState *core.ReasoningState
		emittedVisible bool
	)
	for {
		var (
			event provider.StreamEvent
			ok    bool
		)
		select {
		case <-ctx.Done():
			return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible), wrapAppError(ctx.Err())
		case event, ok = <-events:
			if !ok {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible),
						wrapAppError(ctxErr)
				}
				return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible), core.NewError(
					core.ErrUpstream,
					"模型流式响应异常提前中断，请重试。",
					errors.New("provider stream closed without a terminal event"),
				)
			}
		}

		switch event.Kind {
		case provider.StreamTextDelta:
			parts = appendTextPart(parts, core.BlockText, event.Text, makeOutputSlot(event.OutputIndex))
			emittedVisible = true
			if onDelta != nil {
				onDelta(Delta{
					Kind: DeltaText,
					Text: event.Text,
				})
			}

		case provider.StreamThinkingDelta:
			parts = appendTextPart(parts, core.BlockThinking, event.Text, makeOutputSlot(event.OutputIndex))
			emittedVisible = true
			if onDelta != nil {
				onDelta(Delta{
					Kind: DeltaThinking,
					Text: event.Text,
				})
			}

		case provider.StreamToolCall:
			parts = append(parts, collectedPart{
				kind:     core.BlockToolCall,
				toolCall: event.ToolCall,
				slot:     makeOutputSlot(event.OutputIndex),
			})
			emittedVisible = true
			if onDelta != nil {
				onDelta(Delta{
					Kind:     DeltaToolCall,
					ToolCall: event.ToolCall,
				})
			}

		case provider.StreamReasoningState:
			if event.ReasoningState != nil {
				reasoningState = event.ReasoningState
			}

		case provider.StreamUsage:
			usage = mergeUsage(usage, event.Usage)

		case provider.StreamComplete:
			if ctxErr := ctx.Err(); ctxErr != nil {
				return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible), wrapAppError(ctxErr)
			}
			return assembleStreamResponse(parts, reasoningState, usage, event.StopReason, emittedVisible), nil

		case provider.StreamError:
			if ctxErr := ctx.Err(); ctxErr != nil {
				return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible), wrapAppError(ctxErr)
			}
			return assembleStreamResponse(parts, reasoningState, usage, "", emittedVisible), wrapAppError(event.Err)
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
	kind     core.BlockKind
	text     *strings.Builder
	toolCall provider.ToolCall
	slot     outputSlot
}

func appendTextPart(
	parts []collectedPart,
	kind core.BlockKind,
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

func assembleStreamResponse(
	parts []collectedPart,
	reasoningState *core.ReasoningState,
	usage core.Usage,
	stopReason provider.StopReason,
	emittedVisible bool,
) Response {
	if len(parts) > 1 && parts[0].slot.set {
		slices.SortStableFunc(parts, func(left, right collectedPart) int {
			return cmp.Compare(left.slot.index, right.slot.index)
		})
	}

	blocks := make([]core.ContentBlock, 0, len(parts))
	var (
		textBuf     strings.Builder
		toolCalls   []provider.ToolCall
		lastKind    core.BlockKind
		lastSlot    outputSlot
		hasLastPart bool
	)
	for _, part := range parts {
		switch part.kind {
		case core.BlockText:
			text := part.text.String()
			textBuf.WriteString(text)
			if hasLastPart && lastKind == core.BlockText && lastSlot == part.slot {
				blocks[len(blocks)-1].Text += text
				continue
			}
			blocks = append(blocks, core.TextBlock(text))

		case core.BlockThinking:
			text := part.text.String()
			if hasLastPart && lastKind == core.BlockThinking && lastSlot == part.slot {
				blocks[len(blocks)-1].Text += text
				continue
			}
			blocks = append(blocks, core.ThinkingBlock(text))

		case core.BlockToolCall:
			blocks = append(blocks, core.ToolCallBlock(
				part.toolCall.ID,
				part.toolCall.Name,
				json.RawMessage(part.toolCall.Arguments),
			))
			toolCalls = append(toolCalls, part.toolCall)
		}
		lastKind = part.kind
		lastSlot = part.slot
		hasLastPart = true
	}

	return Response{
		Blocks:              blocks,
		Text:                textBuf.String(),
		ToolCalls:           toolCalls,
		ReasoningState:      reasoningState,
		StopReason:          stopReason,
		Usage:               usage,
		Attempts:            1,
		TotalUsage:          usage,
		EmittedVisibleDelta: emittedVisible,
	}
}

func mergeUsage(dst, delta core.Usage) core.Usage {
	if delta.Input != nil {
		dst.Input = delta.Input
	}
	if delta.Output != nil {
		dst.Output = delta.Output
	}
	if delta.CacheRead != nil {
		dst.CacheRead = delta.CacheRead
	}
	if delta.CacheWrite != nil {
		dst.CacheWrite = delta.CacheWrite
	}
	if delta.Reasoning != nil {
		dst.Reasoning = delta.Reasoning
	}
	return dst
}

func wrapAppError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*core.AppError](err); ok {
		return err
	}
	return core.WrapError(core.ErrorKindOf(err), "", err)
}
