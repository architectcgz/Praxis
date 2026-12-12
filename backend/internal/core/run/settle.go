package run

import (
	"context"
	"errors"
	"log/slog"

	"praxis/core"
	"praxis/internal/core/run/hook"
)

// settle 是正式 Run 的唯一终态出口。只有持久化确认过的累计才能发布给外部及后续任务。
func (r *Run) settle(err error) (core.RunOutcome, *core.Failure) {
	timing := r.span.End()
	stats := *r.stats.Load()
	totals := r.agent.Totals()
	summary := core.RunSummary{
		Outcome:    core.RunOutcomeCompleted,
		DurationMS: timing.DurationMS,
		Run:        stats,
		Total:      totals,
	}
	summary.Total.AddRun(stats)
	state := core.AgentIdle
	if interrupted(r.ctx, err) {
		state = core.AgentInterrupted
		summary.Outcome = core.RunOutcomeInterrupted
		summary.Error = &core.Failure{Code: string(core.ErrRequestCanceled)}
	} else if err != nil {
		state = core.AgentFailed
		summary.Outcome = core.RunOutcomeFailed
		summary.Error = new(failure(err, core.ErrExecutionFailed))
		slog.Warn("run failed", "run", r.id, "code", summary.Error.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.deps.CommitTimeout)
	_, writeErr := r.sess.AppendHistoryAndSync(ctx, r.agent, r.id, core.NewRunSummaryEntry(timing.FinishedAt, summary))
	cancel()
	if writeErr == nil {
		totals = summary.Total
		r.agent.RecordSettlement(summary.Outcome, totals)
		r.emit("", core.RunEnded{
			StartedAt:  timing.StartedAt,
			EndedAt:    timing.FinishedAt,
			DurationMS: timing.DurationMS,
			State:      state,
			Outcome:    summary.Outcome,
			Error:      summary.Error,
			Run:        stats,
			Total:      totals,
		})
	} else {
		slog.Error("run settlement failed", "run", r.id, "error", writeErr)
		summary.Outcome = core.RunOutcomeFailed
		summary.Error = &core.Failure{Code: string(core.ErrExecutionStorageError)}
		r.emit("", core.RunExitedUncommitted{State: core.AgentFailed, Error: *summary.Error})
	}
	result := hook.RunResult{
		ProjectID:   r.sess.ProjectID(),
		SessionID:   r.sess.ID(),
		AgentID:     r.agent.ID(),
		RunID:       r.id,
		Role:        r.agent.Header().Role,
		Committed:   writeErr == nil,
		Totals:      totals,
		UserInput:   r.input,
		FinalOutput: r.finalText,
		Outcome:     summary.Outcome,
		Stats:       stats,
	}
	if summary.Error != nil {
		result.FailureCode = core.ErrorCode(summary.Error.Code)
	}
	observe, stop := context.WithTimeout(context.Background(), r.deps.CommitTimeout)
	defer stop()
	if hookErr := r.deps.Hooks.AfterRun(observe, result); hookErr != nil {
		slog.Warn("run observer failed", "run", r.id, "code", core.CodeOf(hookErr))
	}
	return summary.Outcome, summary.Error
}

func storageError(err error) error {
	return core.NewError(core.ErrExecutionStorageError, nil, err)
}

func interrupted(ctx context.Context, err error) bool {
	return !errors.Is(err, core.ErrExecutionStorageError) && errors.Is(ctx.Err(), context.Canceled)
}

func failure(err error, fallback core.ErrorCode) core.Failure {
	if code := core.CodeOf(err); code != "" {
		return core.Failure{Code: string(code), Params: core.ParamsOf(err)}
	}
	switch {
	case errors.Is(err, context.Canceled):
		fallback = core.ErrRequestCanceled
	case errors.Is(err, context.DeadlineExceeded):
		fallback = core.ErrExecutionTimeout
	}
	return core.Failure{Code: string(fallback)}
}
