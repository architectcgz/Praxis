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

// 区分调用方主动取消等待与会话关闭/应用退出取消，防止后台结果误把生命周期取消归类为 request_canceled。
var errCompactionCallerCanceled = errors.New("compaction canceled by caller")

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

// Compaction 表示一次已占主槽的后台主动压缩句柄，调用方释放会话短操作资格后再等待结果。
type Compaction struct {
	done   chan struct{}
	cancel context.CancelCauseFunc
	result CompactResult
	err    error
}

// Wait 等待主动压缩完成并释放主槽；若调用方上下文取消或超时则同步取消后台压缩请求。
func (o *Compaction) Wait(ctx context.Context) (CompactResult, error) {
	select {
	case <-o.done:
		return o.result, o.err
	default:
	}
	select {
	case <-o.done:
		return o.result, o.err
	case <-ctx.Done():
		o.cancel(errCompactionCallerCanceled)
		return CompactResult{}, ctx.Err()
	}
}

// StartCompaction 在持有会话短操作资格时同步占槽并启动主代理主动上下文压缩，
// 保证与 StartMainRun 互斥且可被 StopActive / StopSession / Shutdown 立即取消并等待收尾。
func (c *Coordinator) StartCompaction(
	ctx context.Context,
	sess *session.Session,
	req CompactSessionRequest,
) (*Compaction, error) {
	slot, err := c.acquireMainSlot(ctx, sess, req.Model, slotCompaction)
	if err != nil {
		return nil, err
	}
	op := &Compaction{
		done:   make(chan struct{}),
		cancel: slot.cancel,
	}
	go c.runCompaction(slot, req.Focus, op)
	return op, nil
}

func (c *Coordinator) runCompaction(slot *mainSlot, focus string, op *Compaction) {
	defer func() {
		// 先释放主槽再唤醒等待者，保证调用方返回后立即提交新任务不会误撞忙态。
		c.release(slot)
		close(op.done)
	}()

	result, err := c.executeCompaction(slot, focus)
	if err != nil {
		op.err = compactionError(slot.ctx, err)
		return
	}
	op.result = result
}

func (c *Coordinator) executeCompaction(slot *mainSlot, focus string) (CompactResult, error) {
	primary := slot.sess.Primary()
	entries, err := slot.sess.ReadContextHistory(slot.ctx, primary.ID())
	if err != nil {
		return CompactResult{}, fmt.Errorf("read context history: %w", err)
	}

	instructions := c.systemPrompt(slot.sess.WorkDir(), "")
	modelCtx := modelctx.Build(instructions, entries)
	catalog := tools.DescribeToolSet(
		c.deps.Registry.ToolsForRole(core.AgentRolePrimary),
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
	summarize := func(parentCtx context.Context, summaryReq provider.Request) (modelctx.SummaryResponse, error) {
		summaryCtx, cancel := context.WithTimeoutCause(parentCtx, summaryTimeout, errStageTimeout)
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
		if callErr != nil {
			callErr = normalizeStageTimeout(parentCtx, summaryCtx, core.ModelStageSummary, callErr)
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
		return CompactResult{}, err
	}
	if !res.Changed {
		return CompactResult{
			Changed:      false,
			BeforeTokens: res.BeforeTokens,
			AfterTokens:  res.AfterTokens,
		}, nil
	}
	if err := slot.ctx.Err(); err != nil {
		return CompactResult{}, err
	}

	nextTotal := primary.Totals()
	nextTotal.AddModelUsage(compactAttempts, compactUsage)
	summaryEntry := res.Summary
	summaryPayload := *summaryEntry.Summary
	summaryPayload.Usage = nil
	summaryPayload.Compaction = &core.CompactionStats{
		ModelRequests: compactAttempts,
		Usage:         compactUsage,
	}
	summaryEntry.Summary = &summaryPayload

	commitCtx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	_, err = slot.sess.AppendHistoryAndSync(commitCtx, primary, summaryEntry)
	cancel()
	if err != nil {
		return CompactResult{}, wrapCommitStorageError("append compaction summary", commitCtx, err)
	}
	primary.RecordTotals(nextTotal)
	return CompactResult{
		Changed:      true,
		BeforeTokens: res.BeforeTokens,
		AfterTokens:  res.AfterTokens,
	}, nil
}

// compactionError 是主动压缩的唯一错误收口：存储族错误映射为 execution_storage_error，
// 槽位取消按原因区分调用方取消与生命周期取消，其余结构化错原样透传。
func compactionError(slotCtx context.Context, err error) error {
	if isStorageError(err) {
		return projectExecutionStorageError(err)
	}
	if slotCtx.Err() != nil {
		return compactionCancelError(slotCtx)
	}
	return err
}

func compactionCancelError(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, errCompactionCallerCanceled) {
		return context.Canceled
	}
	return core.NewError(core.ErrExecutionCancelled, nil, cause)
}
