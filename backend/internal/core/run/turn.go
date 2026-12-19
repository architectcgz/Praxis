package run

import (
	"context"
	"time"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/modelcall"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

type turn struct {
	params loopParams
	result turnResult
}

func (l loop) executeTurn(ctx context.Context, t *turn, value *modelctx.ModelContext, budget *modelctx.Budget) error {
	req, shape, err := l.prepareRequest(ctx, t, value, budget)
	if err != nil {
		return err
	}
	source := t.params.source
	resp, err := t.params.streamIteration(ctx, source.TurnID, req, func(d modelcall.Delta) {
		l.emitDelta(source, d)
	})
	t.recordUsage(resp)
	if err != nil {
		return err
	}
	if tokens := resp.Usage.InputTokens; tokens != nil {
		budget.Observe(*value, shape, int(*tokens))
	}
	blocks := resp.Blocks
	if blocks == nil {
		blocks = []core.ContentBlock{}
	}
	message := core.Message{
		Role:       core.MessageRoleAssistant,
		Content:    blocks,
		Model:      new(req.Model.Choice()),
		StopReason: resp.StopReason,
		Timing:     resp.Timing,
	}
	if resp.Usage.Reported() {
		message.Usage = &resp.Usage
	}
	if err := l.appendMessage(t, value, message); err != nil {
		return err
	}
	t.result.assistantMessage = &message
	t.result.hasToolCalls = len(resp.ToolCalls) > 0
	if !t.result.hasToolCalls {
		return ctx.Err()
	}
	return l.executeTools(ctx, t, value, req.LoadedTools, resp.ToolCalls)
}

func (t *turn) recordUsage(resp modelcall.Response) {
	t.result.stats.ModelRequests += uint64(resp.Attempts)
	t.result.stats.Usage.AddTotals(resp.TotalUsage)
}

func (l loop) emitDelta(source core.EventSource, d modelcall.Delta) {
	var payload core.EventPayload
	switch d.Kind {
	case modelcall.DeltaText:
		payload = core.TextDelta{Text: d.Text}
	case modelcall.DeltaThinking:
		payload = core.ThinkingDelta{Text: d.Text}
	case modelcall.DeltaToolCall:
		payload = core.ToolCall{
			CallID: d.ToolCall.ID,
			Name:   d.ToolCall.Name,
			Input:  d.ToolCall.Arguments,
		}
	default:
		return
	}
	l.emit(core.Event{Source: source, Payload: payload})
}

func (l loop) prepareRequest(
	ctx context.Context, t *turn, value *modelctx.ModelContext, budget *modelctx.Budget,
) (provider.Request, string, error) {
	p := t.params
	req := provider.Request{
		PromptCacheKey: p.source.AgentID,
		Model:          p.model,
		SystemPrompt:   value.SystemPrompt,
		Messages:       value.Entries,
		Tools:          p.tools.Immediate(),
		DeferredTools:  p.tools.Deferred(),
		LoadedTools:    p.tools.FilterLoaded(value.LoadedTools()),
	}
	shape := modelctx.RequestShapeKey(req)
	check, err := budget.Check(*value, req, shape)
	if err != nil || !check.NeedsCompression {
		return req, shape, err
	}
	opts := modelctx.CompressOptions{
		SessionID: p.source.SessionID,
		AgentID:   p.source.AgentID,
		RunID:     p.source.RunID,
		AgentRole: p.agent.Header().Role,
		Request:   req,
		Budget:    check,
	}
	summarize := func(parentCtx context.Context, req provider.Request) (modelctx.SummaryResponse, error) {
		summaryCtx, cancel := context.WithTimeoutCause(parentCtx, summaryTimeout, errStageTimeout)
		defer cancel()
		resp, err := p.completeSummary(summaryCtx, p.source.TurnID, req)
		t.recordUsage(resp)
		if err != nil {
			err = normalizeStageTimeout(parentCtx, summaryCtx, core.ModelStageSummary, err)
		}
		return modelctx.SummaryResponse{
			Text:       resp.Text,
			StopReason: resp.StopReason,
			Usage:      resp.Usage,
		}, err
	}
	result, err := l.compressor.Compress(ctx, *value, opts, summarize)
	if err != nil {
		return req, shape, err
	}
	if result.Changed {
		commit, cancel := context.WithTimeout(context.Background(), commitTimeout)
		entry, err := p.sess.AppendHistory(commit, p.agent, result.Summary)
		cancel()
		if err != nil {
			return req, shape, wrapCommitStorageError("append summary", commit, err)
		}
		*value = result.CommitSummaryOffset(entry.Offset)
		budget.Reset()
		req.Messages = value.Entries
	}
	return req, shape, nil
}

func (l loop) executeTools(
	ctx context.Context, t *turn, value *modelctx.ModelContext, loaded []string, calls []provider.ToolCall,
) error {
	p := t.params
	batch, execErr := l.executor.ExecuteBatch(ctx, toolexecution.BatchRequest{
		Source:      p.source,
		WorkDir:     p.sess.WorkDir(),
		Calls:       calls,
		ResolveTool: func(name string) (tools.Tool, *tools.CallError) { return p.tools.Resolve(name, loaded) },
		Authorizer:  p.authorizer,
		Emit:        l.emit,
	})
	t.result.stats.Usage.AddTotals(batch.ReviewUsage)
	t.result.stats.ModelRequests += uint64(batch.ReviewAttempts)
	t.result.stats.ToolCalls += uint64(len(calls))
	// 取消时执行器也会填齐未执行项；必须保存整批回执，避免下次上下文携带悬空调用。
	blocks := make([]core.ContentBlock, 0, len(batch.Results))
	for _, item := range batch.Results {
		r := item.Result
		block := core.NewToolResultBlock(item.CallID, item.ToolName, r.Text, r.Error, item.Timing, r.LoadedTools)
		blocks = append(blocks, block)
	}
	message := core.Message{Role: core.MessageRoleTool, Content: blocks}
	if err := l.appendMessage(t, value, message); err != nil {
		return err
	}
	if execErr != nil {
		return execErr
	}
	return ctx.Err()
}

func (l loop) appendMessage(t *turn, value *modelctx.ModelContext, message core.Message) error {
	p := t.params
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	entry, err := p.sess.AppendHistory(ctx, p.agent, core.NewMessageEntry(time.Now().UTC(), message))
	if err != nil {
		return wrapCommitStorageError("append message", ctx, err)
	}
	value.Append(entry)
	return nil
}
