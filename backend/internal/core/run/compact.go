package run

import (
	"context"
	"errors"
	"fmt"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/session"
	"praxis/internal/modelcall"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

var (
	// 区分调用方主动取消等待与会话关闭/应用退出取消，防止后台结果误把生命周期取消归类为 request_canceled。
	errCompactionCallerCanceled = errors.New("compaction canceled by caller")
	// 隔离内部摘要阶段超时与调用方请求超时，避免外层 errors.Is(err, context.DeadlineExceeded) 误判为 request_timeout。
	errSummaryTimeout = errors.New("summary model request exceeded timeout")
)

// CompactSessionRequest 描述在空闲会话上主动压缩主代理上下文的参数。
type CompactSessionRequest struct {
	Model core.ModelChoice
	Focus string
}

// CompactResult 描述一次主动上下文压缩结果与前后估算 Token 变化。
type CompactResult struct {
	Changed      bool `json:"changed"`
	BeforeTokens int  `json:"beforeTokens"`
	AfterTokens  int  `json:"afterTokens"`
}

// CompactionOp 表示一次已占主槽的后台主动压缩句柄，调用方释放会话短操作资格后再等待结果。
type CompactionOp struct {
	done   chan struct{}
	cancel context.CancelCauseFunc
	result CompactResult
	err    error
}

// Wait 等待主动压缩完成并释放主槽；若调用方上下文取消或超时则同步取消后台压缩请求。
func (o *CompactionOp) Wait(ctx context.Context) (CompactResult, error) {
	select {
	case <-o.done:
		return o.result, o.err
	case <-ctx.Done():
		o.cancel(errCompactionCallerCanceled)
		return CompactResult{}, ctx.Err()
	}
}

// StartCompaction 在持有会话短操作资格时同步占槽并启动主代理主动上下文压缩，
// 保证与 StartMainRun 互斥且可被 StopSession / Shutdown 立即取消并等待收尾。
func (c *Coordinator) StartCompaction(
	ctx context.Context,
	sess *session.Session,
	req CompactSessionRequest,
) (*CompactionOp, error) {
	slot, err := c.acquireMainSlot(ctx, sess, req.Model, slotCompaction)
	if err != nil {
		return nil, err
	}
	op := &CompactionOp{
		done:   make(chan struct{}),
		cancel: slot.cancel,
	}
	go c.runCompaction(slot, req.Focus, op)
	return op, nil
}

func (c *Coordinator) runCompaction(slot *mainSlot, focus string, op *CompactionOp) {
	defer func() {
		// 先释放主槽再唤醒等待者，保证调用方返回后立即提交新任务不会误撞忙态。
		c.release(slot)
		close(op.done)
	}()

	primary := slot.sess.Primary()
	entries, err := slot.sess.ReadContextHistory(slot.ctx, primary.ID())
	if err != nil {
		if slot.ctx.Err() != nil {
			op.err = compactionCancelError(slot.ctx)
			return
		}
		op.err = storageError(err)
		return
	}

	instructions := c.deps.Config.Agents.Primary().Instructions
	modelCtx := modelctx.Build(instructions, entries)
	catalog := tools.DescribeToolSet(
		tools.EnabledBusinessTools(c.deps.Registry, c.deps.Config.EnabledTools, core.AgentRolePrimary),
		tools.SubagentDescriptors(core.AgentRolePrimary),
	)
	baseReq := provider.Request{
		Model:         slot.model,
		SystemPrompt:  modelCtx.SystemPrompt,
		Messages:      modelCtx.Entries,
		Tools:         catalog.Immediate,
		DeferredTools: catalog.Deferred,
		LoadedTools:   catalog.FilterLoaded(modelCtx.LoadedTools()),
	}

	var (
		compactAttempts uint64
		compactUsage    core.UsageTotals
	)
	summarize := func(ctx context.Context, summaryReq provider.Request) (modelctx.SummaryResponse, error) {
		summaryCtx, cancel := context.WithTimeout(ctx, summaryTimeout)
		defer cancel()
		resp, callErr := modelcall.Retry(
			summaryCtx,
			defaultRetryPolicy,
			func(attemptCtx context.Context, _ int) (modelcall.Response, error) {
				return c.deps.ModelClient.Complete(attemptCtx, summaryReq)
			},
		)
		compactAttempts += uint64(resp.Attempts)
		compactUsage.AddTotals(resp.TotalUsage)
		if callErr != nil && slot.ctx.Err() == nil &&
			(core.CodeOf(callErr) == core.ErrExecutionTimeout ||
				errors.Is(summaryCtx.Err(), context.DeadlineExceeded)) {
			callErr = core.NewError(
				core.ErrExecutionTimeout,
				map[string]any{core.ErrParamStage: string(core.ModelStageSummary)},
				fmt.Errorf("%w: %v", errSummaryTimeout, callErr),
			)
		}
		return modelctx.SummaryResponse{
			Text:       resp.Text,
			StopReason: resp.StopReason,
			Usage:      resp.Usage,
		}, callErr
	}

	res, err := c.deps.Compressor.Compact(
		slot.ctx,
		modelCtx,
		modelctx.CompactOptions{
			SessionID: slot.sessionID,
			AgentID:   slot.agentID,
			Request:   baseReq,
			Focus:     focus,
		},
		summarize,
	)
	if err != nil {
		if slot.ctx.Err() != nil {
			op.err = compactionCancelError(slot.ctx)
			return
		}
		op.err = err
		return
	}
	if !res.Changed {
		op.result = CompactResult{
			Changed:      false,
			BeforeTokens: res.BeforeTokens,
			AfterTokens:  res.AfterTokens,
		}
		return
	}
	if slot.ctx.Err() != nil {
		op.err = compactionCancelError(slot.ctx)
		return
	}

	nextTotal := primary.Totals()
	nextTotal.AddModelUsage(compactAttempts, compactUsage)
	summaryEntry := res.Summary
	summaryPayload := *summaryEntry.Summary
	summaryPayload.Total = &nextTotal
	summaryEntry.Summary = &summaryPayload

	commitCtx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	_, err = slot.sess.AppendHistoryAndSync(commitCtx, primary, "", summaryEntry)
	cancel()
	if err != nil {
		op.err = storageError(err)
		return
	}
	primary.RecordTotals(nextTotal)
	op.result = CompactResult{
		Changed:      true,
		BeforeTokens: res.BeforeTokens,
		AfterTokens:  res.AfterTokens,
	}
}

func compactionCancelError(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, errCompactionCallerCanceled) {
		return context.Canceled
	}
	return core.NewError(core.ErrExecutionCancelled, nil, cause)
}
