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
	params LoopParams
	result TurnResult
}

func (t *turn) emit(payload core.EventPayload) { t.params.Emit(t.result.TurnID, payload) }

func (l *Loop) executeTurn(ctx context.Context, t *turn, value *modelctx.ModelContext, budget *modelctx.Budget) error {
	req, shape, err := l.prepareRequest(ctx, t, value, budget)
	if err != nil {
		return err
	}
	resp, err := t.params.StreamIteration(ctx, t.result.TurnID, req, t.delta)
	t.recordUsage(resp)
	if err != nil {
		return err
	}
	if tokens := resp.Usage.InputTokens; tokens != nil {
		budget.Observe(*value, shape, int(*tokens))
	}
	message := core.Message{
		Role:       core.MessageRoleAssistant,
		Content:    resp.Blocks,
		Model:      new(req.Model.Choice()),
		StopReason: resp.StopReason,
		Timing:     resp.Timing,
		Usage:      &resp.Usage,
	}
	if err := l.appendMessage(t, value, message); err != nil {
		return err
	}
	t.result.AssistantMessage = &message
	t.result.HasToolCalls = len(resp.ToolCalls) > 0
	if !t.result.HasToolCalls {
		return ctx.Err()
	}
	return l.executeTools(ctx, t, value, req.LoadedTools, resp.ToolCalls)
}

func (t *turn) recordUsage(resp modelcall.Response) {
	t.result.Stats.ModelRequests += uint64(resp.Attempts)
	t.result.Stats.Usage.AddTotals(resp.TotalUsage)
}

func (t *turn) delta(d modelcall.Delta) {
	switch d.Kind {
	case modelcall.DeltaText:
		t.emit(core.TextDelta{Text: d.Text})
	case modelcall.DeltaThinking:
		t.emit(core.ThinkingDelta{Text: d.Text})
	case modelcall.DeltaToolCall:
		t.emit(core.ToolCall{
			CallID: d.ToolCall.ID,
			Name:   d.ToolCall.Name,
			Input:  d.ToolCall.Arguments,
		})
	}
}

func (l *Loop) prepareRequest(
	ctx context.Context, t *turn, value *modelctx.ModelContext, budget *modelctx.Budget,
) (provider.Request, string, error) {
	p := t.params
	req := provider.Request{
		PromptCacheKey: p.Agent.ID(),
		Model:          p.Model,
		SystemPrompt:   value.SystemPrompt,
		Messages:       value.Entries,
		Tools:          p.Tools.Immediate(),
		DeferredTools:  p.Tools.Deferred(),
		LoadedTools:    p.Tools.FilterLoaded(value.LoadedTools()),
	}
	shape := modelctx.RequestShapeKey(req)
	check, err := budget.Check(*value, req, shape)
	if err != nil || !check.NeedsCompression {
		return req, shape, err
	}
	opts := modelctx.CompressOptions{
		SessionID:       p.Session.ID(),
		AgentID:         p.Agent.ID(),
		RunID:           p.RunID,
		AgentRole:       p.Agent.Header().Role,
		Request:         req,
		EstimatedTokens: check.EstimatedTokens,
	}
	summarize := func(ctx context.Context, req provider.Request) (modelctx.SummaryResponse, error) {
		ctx, cancel := context.WithTimeout(ctx, l.SummaryTimeout)
		defer cancel()
		resp, err := p.CompleteSummary(ctx, t.result.TurnID, req)
		t.recordUsage(resp)
		return modelctx.SummaryResponse{
			Text:       resp.Text,
			StopReason: resp.StopReason,
			Usage:      resp.Usage,
		}, err
	}
	result, err := l.Compressor.Compress(ctx, *value, opts, summarize)
	if err != nil {
		return req, shape, err
	}
	if result.Changed {
		commit, cancel := context.WithTimeout(context.Background(), l.CommitTimeout)
		entry, err := p.Session.AppendHistory(commit, p.Agent, p.RunID, result.Summary)
		cancel()
		if err != nil {
			return req, shape, storageError(err)
		}
		*value = result.CommitSummaryOffset(entry.Offset)
		budget.Reset()
		req.Messages = value.Entries
		req.LoadedTools = p.Tools.FilterLoaded(value.LoadedTools())
		shape = modelctx.RequestShapeKey(req)
		check, err = budget.Check(*value, req, shape)
		if err != nil {
			return req, shape, err
		}
	}
	if check.ExceedsBudget {
		return req, shape, core.NewError(core.ErrExecutionResourceLimit, nil, nil)
	}
	return req, shape, nil
}

func (l *Loop) executeTools(
	ctx context.Context, t *turn, value *modelctx.ModelContext, loaded []string, calls []provider.ToolCall,
) error {
	p := t.params
	batch, execErr := l.Executor.ExecuteBatch(ctx, toolexecution.BatchRequest{
		SessionID:   p.Session.ID(),
		AgentID:     p.Agent.ID(),
		RunID:       p.RunID,
		TurnID:      t.result.TurnID,
		ProjectPath: p.Session.ProjectPath(),
		Calls:       calls,
		ResolveTool: func(name string) tools.Tool { return p.Tools.Resolve(name, loaded) },
		Authorizer:  p.Authorizer,
		Emit:        t.emit,
	})
	t.result.Stats.Usage.AddTotals(batch.ReviewUsage)
	t.result.Stats.ModelRequests += uint64(batch.ReviewAttempts)
	t.result.Stats.ToolCalls += uint64(len(calls))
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
	t.result.ToolMessage = &message
	if execErr != nil {
		return execErr
	}
	return ctx.Err()
}

func (l *Loop) appendMessage(t *turn, value *modelctx.ModelContext, message core.Message) error {
	p := t.params
	ctx, cancel := context.WithTimeout(context.Background(), l.CommitTimeout)
	defer cancel()
	entry, err := p.Session.AppendHistory(ctx, p.Agent, p.RunID, core.NewMessageEntry(time.Now().UTC(), message))
	if err != nil {
		return storageError(err)
	}
	value.Append(entry)
	return nil
}
