package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// runDeps 持有单次主/子代理执行期真正消费的最小只读依赖与当次事件回调。
type runDeps struct {
	ModelClient modelcall.Client
	Compressor  *modelctx.Compressor
	Executor    *toolexecution.Executor
	Hooks       *hook.RunDispatcher
	Emit        func(core.Event)
}

// agentRun 为单次主/子代理执行体，启动后由单协程独占秒表、累计统计与答复正文，无需额外锁。
type agentRun struct {
	deps         runDeps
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
	stats        core.RunStats
	finalText    string
}

func (c *Coordinator) newMainRun(
	slot *mainSlot,
	prompt string,
	extraSystemPrompt string,
	emit func(core.Event),
) *agentRun {
	workDir := slot.sess.WorkDir()
	execDeps := runDeps{
		ModelClient: c.deps.ModelClient,
		Compressor:  c.deps.Compressor,
		Executor:    c.deps.Executor,
		Hooks:       c.deps.Hooks,
		Emit:        emit,
	}
	r := &agentRun{
		deps:         execDeps,
		ctx:          slot.ctx,
		id:           slot.runID,
		sess:         slot.sess,
		agent:        slot.sess.Primary(),
		model:        slot.model,
		instructions: c.systemPrompt(workDir, extraSystemPrompt),
		input:        prompt,
	}
	r.startClock()
	r.children = newSubagentGroup(parentRun{
		deps:    execDeps,
		agents:  c.deps.Agents,
		ctx:     r.ctx,
		id:      r.id,
		sess:    r.sess,
		agentID: r.agent.ID(),
		model:   r.model,
		validateDelegation: func(names []string) ([]tools.Tool, *tools.CallError) {
			return r.tools.ValidateDelegation(names)
		},
	})
	authorized := c.deps.Registry.ToolsForRole(core.AgentRolePrimary)
	r.bindTools(authorized, r.children)
	r.authorizer = c.deps.ApprovalGate.ForRun(approval.RunContext{
		WorkDir:          workDir,
		UserInput:        r.input,
		Model:            r.model,
		ApprovalMode:     r.sess.ApprovalMode,
		Emit:             emit,
		CompleteReview:   r.complete(core.ModelStageRiskReview),
		OnWaitingChanged: r.changeWaiting,
	})
	return r
}

func (r *agentRun) bindTools(authorized []tools.Tool, group *SubagentGroup) {
	role := r.agent.Header().Role
	for _, tool := range tools.NewSubagentTools(group) {
		if tools.AppliesToRole(tool, role) {
			authorized = append(authorized, tool)
		}
	}
	r.tools = tools.NewToolSet(authorized)
}

func (r *agentRun) startClock() {
	r.span = platform.StartSpan()
	r.startedAt = r.span.Snapshot().StartedAt
}

func (r *agentRun) changeWaiting(waiting bool) {
	state := core.AgentExecuting
	if waiting {
		state = core.AgentWaiting
	}
	r.emit("", core.AgentStateChanged{State: state})
}

func (r *agentRun) eventSource(turnID string) core.EventSource {
	return core.EventSource{
		SessionID: r.sess.ID(),
		AgentID:   r.agent.ID(),
		RunID:     r.id,
		TurnID:    turnID,
	}
}

func (r *agentRun) emit(turnID string, payload core.EventPayload) {
	r.deps.Emit(core.Event{Source: r.eventSource(turnID), Payload: payload})
}

func (r *agentRun) execute() MainRunResult {
	err := r.iterate()
	if r.children != nil {
		r.children.CloseAndWait()
	}
	return r.settle(err)
}

func (r *agentRun) iterate() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	start := hook.RunStart{
		SessionID: r.sess.ID(),
		AgentID:   r.agent.ID(),
		RunID:     r.id,
		Role:      r.agent.Header().Role,
		Model:     r.model.Choice(),
	}
	if err := r.deps.Hooks.BeforeRun(r.ctx, start); err != nil {
		return wrapHookError(err)
	}
	entries, err := r.sess.ReadContextHistory(r.ctx, r.agent.ID())
	if err != nil {
		return fmt.Errorf("read context history: %w", err)
	}
	params := loopParams{
		source:          r.eventSource(""),
		sess:            r.sess,
		agent:           r.agent,
		model:           r.model,
		tools:           r.tools,
		authorizer:      r.authorizer,
		streamIteration: r.stream,
		completeSummary: r.complete(core.ModelStageSummary),
	}
	l := loop{
		emit:       r.deps.Emit,
		compressor: r.deps.Compressor,
		executor:   r.deps.Executor,
	}
	return l.execute(r.ctx, modelctx.Build(r.instructions, entries), params, r.recordTurn)
}

// recordTurn 主任务只交付最后一轮答复；子任务中断也要保留最近一次可读的阶段成果。
func (r *agentRun) recordTurn(result turnResult) {
	r.stats.Add(result.stats)
	if result.assistantMessage != nil {
		var text strings.Builder
		for _, block := range result.assistantMessage.Content {
			if block.Kind == core.ContentBlockText {
				text.WriteString(block.Text)
			}
		}
		if r.children != nil || text.Len() > 0 {
			r.finalText = text.String()
		}
	}
}

func (r *agentRun) complete(stage core.ModelRequestStage) func(
	context.Context, string, provider.Request,
) (modelcall.Response, error) {
	return func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error) {
		return r.request(ctx, turnID, stage, req, nil)
	}
}

func (r *agentRun) stream(
	ctx context.Context, turnID string, req provider.Request, delta func(modelcall.Delta),
) (modelcall.Response, error) {
	return r.request(ctx, turnID, core.ModelStageIteration, req, delta)
}

func (r *agentRun) request(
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
			return modelcall.Response{}, wrapHookError(err)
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
	resp, err := modelcall.Retry(ctx, defaultRetryPolicy, attemptOnce)
	if err != nil {
		err = normalizeStageTimeout(r.ctx, ctx, stage, err)
	}
	return resp, err
}

func (r *agentRun) finishAttempt(ctx context.Context, call hook.ModelCall, resp modelcall.Response, err error) error {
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
			err = escalateAttemptStorageError(writeErr, err)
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
	r.deps.Hooks.AfterModelRequest(ctx, result)
	return err
}

func (r *agentRun) recordAttemptFailure(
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
		attemptErr := err
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && core.CodeOf(err) == "" {
			attemptErr = ctx.Err()
		}
		end.Status = core.ModelRequestStatusFailed
		end.Error = new(runFailure(attemptErr, end.Stage, r.cancelCode(), core.ErrExecutionProviderError))
		entry = core.NewModelRequestErrorEntry(now, core.ModelRequestError{
			Stage:   end.Stage,
			Error:   *end.Error,
			Partial: partial,
			Timing:  end.Timing,
		})
	}
	commit, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	_, writeErr := r.sess.AppendHistory(commit, r.agent, entry)
	if writeErr != nil && commit.Err() != nil {
		return fmt.Errorf("record model attempt failure timed out: %v", writeErr)
	}
	return writeErr
}
