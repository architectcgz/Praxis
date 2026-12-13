package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/core/session"
	"praxis/internal/modelcall"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

// Run 的执行协程独占上下文、秒表和正文；外部查询只读不可变身份及原子发布的进度。
type Run struct {
	deps         *CoordinatorDependencies
	ctx          context.Context
	id           string
	sess         *session.Session
	agent        *session.Agent
	model        core.ModelConfig
	instructions string
	input        string
	tools        *tools.ToolSet
	authorizer   toolexecution.Authorizer
	children     *SubagentGroup
	span         *platform.Span
	startedAt    time.Time
	waiting      atomic.Bool
	stats        atomic.Pointer[core.RunStats]
	finalText    string
}

func (c *Coordinator) newMainRun(slot *mainSlot) *Run {
	r := &Run{
		deps:         &c.deps,
		ctx:          slot.ctx,
		id:           slot.input.RunID,
		sess:         slot.sess,
		agent:        slot.sess.Primary(),
		model:        slot.model,
		instructions: c.deps.Config.Agents.Primary().Instructions,
		input:        slot.input.Prompt,
	}
	r.startClock()
	r.children = newSubagentGroup(r)
	authorized := tools.EnabledBusinessTools(c.deps.Registry, c.deps.Config.EnabledTools, core.AgentRolePrimary)
	r.bindTools(authorized, r.children)
	r.authorizer = c.deps.ApprovalGate.ForRun(approval.RunContext{
		SessionID:        r.sess.ID(),
		AgentID:          r.agent.ID(),
		RunID:            r.id,
		ProjectPath:      r.sess.ProjectPath(),
		UserInput:        r.input,
		Model:            r.model,
		ApprovalMode:     r.sess.ApprovalMode,
		CompleteReview:   r.complete(core.ModelStageRiskReview),
		OnWaitingChanged: r.changeWaiting,
		Emit:             r.emit,
	})
	return r
}

func (r *Run) bindTools(authorized []tools.Tool, group *SubagentGroup) {
	role := r.agent.Header().Role
	authorized = append(authorized, r.deps.Registry.SystemTools(role)...)
	for _, tool := range tools.NewSubagentTools(group) {
		if tools.AppliesToRole(tool, role) {
			authorized = append(authorized, tool)
		}
	}
	r.tools = tools.NewToolSet(authorized)
}

func (r *Run) startClock() {
	r.span = platform.StartSpan()
	r.startedAt = r.span.Snapshot().StartedAt
	r.stats.Store(new(core.RunStats))
}

func (r *Run) snapshot() ActiveRun {
	state := core.AgentExecuting
	if r.waiting.Load() {
		state = core.AgentWaiting
	}
	return ActiveRun{
		AgentID:   r.agent.ID(),
		RunID:     r.id,
		StartedAt: r.startedAt,
		State:     state,
		Stats:     *r.stats.Load(),
	}
}

func (r *Run) changeWaiting(waiting bool) {
	r.waiting.Store(waiting)
	r.emit("", core.AgentStateChanged{State: r.snapshot().State})
}

func (r *Run) emit(turnID string, payload core.EventPayload) {
	r.deps.Emitter(core.Event{
		Source: core.EventSource{
			ProjectID: r.sess.ProjectID(),
			SessionID: r.sess.ID(),
			AgentID:   r.agent.ID(),
			RunID:     r.id,
			TurnID:    turnID,
		},
		Payload: payload,
	})
}

func (r *Run) execute() (core.RunOutcome, *core.Failure) {
	err := r.iterate()
	if r.children != nil {
		r.children.CloseAndWait()
	}
	return r.settle(err)
}

func (r *Run) iterate() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	start := hook.RunStart{
		ProjectID: r.sess.ProjectID(),
		SessionID: r.sess.ID(),
		AgentID:   r.agent.ID(),
		RunID:     r.id,
		Role:      r.agent.Header().Role,
		Model:     r.model.Choice(),
	}
	if err := r.deps.Hooks.BeforeRun(r.ctx, start); err != nil {
		return core.NewError(core.ErrInternal, nil, err)
	}
	entries, err := r.sess.ReadContextHistory(r.ctx, r.agent.ID())
	if err != nil {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		return storageError(err)
	}
	params := LoopParams{
		RunID:           r.id,
		Session:         r.sess,
		Agent:           r.agent,
		Model:           r.model,
		Tools:           r.tools,
		Authorizer:      r.authorizer,
		Emit:            r.emit,
		StreamIteration: r.stream,
		CompleteSummary: r.complete(core.ModelStageSummary),
	}
	return r.deps.Loop.Execute(r.ctx, modelctx.Build(r.instructions, entries), params, r)
}

// OnTurnEnded 主任务只交付最后一轮答复；子任务中断也要保留最近一次可读的阶段成果。
func (r *Run) OnTurnEnded(_ context.Context, result TurnResult) error {
	stats := *r.stats.Load()
	stats.Add(result.Stats)
	r.stats.Store(&stats)
	if result.AssistantMessage != nil {
		var text strings.Builder
		for _, block := range result.AssistantMessage.Content {
			if block.Kind == core.ContentBlockText {
				text.WriteString(block.Text)
			}
		}
		if r.children != nil || text.Len() > 0 {
			r.finalText = text.String()
		}
	}
	return nil
}

func (r *Run) complete(stage core.ModelRequestStage) func(
	context.Context, string, provider.Request,
) (modelcall.Response, error) {
	return func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error) {
		return r.request(ctx, turnID, stage, req, nil)
	}
}

func (r *Run) stream(
	ctx context.Context, turnID string, req provider.Request, delta func(modelcall.Delta),
) (modelcall.Response, error) {
	return r.request(ctx, turnID, core.ModelStageIteration, req, delta)
}

func (r *Run) request(
	ctx context.Context, turnID string, stage core.ModelRequestStage, req provider.Request, delta func(modelcall.Delta),
) (modelcall.Response, error) {
	attemptOnce := func(attempt context.Context, retry int) (modelcall.Response, error) {
		call := hook.ModelCall{
			SessionID:  r.sess.ID(),
			AgentID:    r.agent.ID(),
			RunID:      r.id,
			TurnID:     turnID,
			RequestID:  platform.NewRequestID(),
			Stage:      stage,
			RetryCount: retry,
			Model:      req.Model.Choice(),
		}
		if err := r.deps.Hooks.BeforeModelRequest(attempt, call); err != nil {
			return modelcall.Response{}, core.NewError(core.ErrInternal, nil, err)
		}
		if err := attempt.Err(); err != nil {
			return modelcall.Response{}, err
		}
		r.emit(turnID, core.ModelRequestStarted{
			RequestID:  call.RequestID,
			Stage:      stage,
			RetryCount: retry,
			Model:      call.Model,
			StartedAt:  time.Now().UTC(),
		})
		var resp modelcall.Response
		var err error
		if delta == nil {
			resp, err = r.deps.ModelClient.Complete(attempt, req)
		} else {
			resp, err = r.deps.ModelClient.Stream(attempt, req, delta)
		}
		return resp, r.finishAttempt(attempt, call, resp, err)
	}
	resp, err := modelcall.Retry(ctx, r.deps.RetryPolicy, attemptOnce)
	if err != nil && !errors.Is(r.ctx.Err(), context.Canceled) && isTimeoutError(err) {
		err = core.NewError(
			core.ErrExecutionTimeout,
			map[string]any{core.ErrParamStage: string(stage)},
			err,
		)
	}
	return resp, err
}

func (r *Run) finishAttempt(ctx context.Context, call hook.ModelCall, resp modelcall.Response, err error) error {
	end := core.ModelRequestEnded{
		RequestID:  call.RequestID,
		Stage:      call.Stage,
		RetryCount: call.RetryCount,
		Timing:     resp.Timing,
		Status:     core.ModelRequestStatusCompleted,
	}
	if resp.Usage.Reported() {
		end.Usage = &resp.Usage
	}
	if err != nil {
		if writeErr := r.recordAttemptFailure(ctx, &end, resp.Blocks, err); writeErr != nil {
			err = fmt.Errorf("%w (model attempt failed: %v)", storageError(writeErr), err)
			end.Status = core.ModelRequestStatusFailed
			end.Error = &core.Failure{Code: string(core.ErrExecutionStorageError)}
		}
	}
	r.emit(call.TurnID, end)
	result := hook.ModelCallResult{
		ModelCall:   call,
		StopReason:  resp.StopReason,
		OutputBytes: len(resp.Text),
		Usage:       resp.Usage,
		Err:         err,
	}
	if resp.Timing != nil {
		result.Timing = *resp.Timing
	}
	if hookErr := r.deps.Hooks.AfterModelRequest(ctx, result); hookErr != nil {
		slog.Warn("model observer failed", "request", call.RequestID, "code", core.CodeOf(hookErr))
	}
	return err
}

func (r *Run) recordAttemptFailure(
	ctx context.Context, end *core.ModelRequestEnded, partial []core.ContentBlock, err error,
) error {
	var entry core.HistoryEntry
	now := time.Now().UTC()
	if errors.Is(ctx.Err(), context.Canceled) ||
		errors.Is(r.ctx.Err(), context.Canceled) ||
		errors.Is(err, context.Canceled) {
		end.Status = core.ModelRequestStatusInterrupted
		entry = core.NewModelRequestInterruptedEntry(now, core.ModelRequestInterrupted{
			Stage:   end.Stage,
			Partial: partial,
			Timing:  end.Timing,
		})
	} else {
		end.Status = core.ModelRequestStatusFailed
		end.Error = new(runFailure(err, end.Stage, core.ErrExecutionProviderError))
		entry = core.NewModelRequestErrorEntry(now, core.ModelRequestError{
			Stage:   end.Stage,
			Error:   *end.Error,
			Partial: partial,
			Timing:  end.Timing,
		})
	}
	commit, cancel := context.WithTimeout(context.Background(), r.deps.CommitTimeout)
	defer cancel()
	_, writeErr := r.sess.AppendHistory(commit, r.agent, r.id, entry)
	return writeErr
}
