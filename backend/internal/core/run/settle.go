package run

import (
	"context"
	"errors"
	"log/slog"

	"praxis/core"
	"praxis/internal/core/run/hook"
)

var (
	// 区分主/子精准用户停止与退出、关页或主子级联取消；子任务上下文由主任务派生，
	// 独立哨兵使主任务停止级联到子任务时自动归类为 execution_cancelled，不与子任务被精准停止混淆。
	errMainUserStopped     = errors.New("main run stopped by user")
	errSubagentUserStopped = errors.New("subagent run stopped by user")
	errExecutionCancelled  = errors.New("run cancelled by lifecycle")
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
		summary.Error = &core.Failure{Code: string(r.cancelCode())}
	} else if err != nil {
		state = core.AgentFailed
		summary.Outcome = core.RunOutcomeFailed
		summary.Error = new(runFailure(err, "", core.ErrExecutionFailed))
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

func (r *Run) cancelCode() core.ErrorCode {
	expected := errSubagentUserStopped
	if r.children != nil {
		expected = errMainUserStopped
	}
	if errors.Is(context.Cause(r.ctx), expected) {
		return core.ErrRequestCanceled
	}
	return core.ErrExecutionCancelled
}

func interrupted(ctx context.Context, err error) bool {
	return !errors.Is(err, core.ErrExecutionStorageError) &&
		!errors.Is(err, core.ErrStorageError) &&
		errors.Is(ctx.Err(), context.Canceled)
}

func isTimeoutError(err error) bool {
	code := core.CodeOf(err)
	if code == core.ErrExecutionTimeout || code == core.ErrRequestTimeout {
		return true
	}
	return code == "" && errors.Is(err, context.DeadlineExceeded)
}

// submitFailure 保留提交前未进入正式 Run 的组 A/B 错误映射（用于 run_not_started）。
func submitFailure(err error) core.Failure {
	if code := core.CodeOf(err); code != "" {
		return core.Failure{
			Code:   string(code),
			Params: core.ParamsOf(err),
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return core.Failure{Code: string(core.ErrRequestCanceled)}
	case errors.Is(err, context.DeadlineExceeded):
		return core.Failure{Code: string(core.ErrRequestTimeout)}
	default:
		return core.Failure{Code: string(core.ErrInternal)}
	}
}

// runFailure 按错误协议将正式运行与模型尝试失败显式归约为组 C 错误码与白名单参数。
func runFailure(err error, stage core.ModelRequestStage, fallback core.ErrorCode) core.Failure {
	params := core.ParamsOf(err)
	switch code := core.CodeOf(err); code {
	case core.ErrExecutionTimeout, core.ErrRequestTimeout:
		return core.Failure{
			Code:   string(core.ErrExecutionTimeout),
			Params: timeoutParams(params, stage),
		}
	case core.ErrExecutionProviderError, core.ErrProviderError:
		return core.Failure{
			Code:   string(core.ErrExecutionProviderError),
			Params: pickParams(params, core.ErrParamHTTPStatus, core.ErrParamReason),
		}
	case core.ErrConfigurationInvalid:
		return core.Failure{
			Code:   string(core.ErrExecutionProviderError),
			Params: pickParams(params, core.ErrParamReason),
		}
	case core.ErrExecutionResourceLimit:
		return core.Failure{
			Code:   string(core.ErrExecutionResourceLimit),
			Params: pickParams(params, core.ErrParamLimit),
		}
	case core.ErrExecutionStorageError, core.ErrStorageError:
		return core.Failure{Code: string(core.ErrExecutionStorageError)}
	case core.ErrExecutionContractError, core.ErrContractError:
		return core.Failure{Code: string(core.ErrExecutionContractError)}
	case core.ErrExecutionInterrupted:
		return core.Failure{Code: string(core.ErrExecutionInterrupted)}
	case core.ErrRequestCanceled:
		return core.Failure{Code: string(core.ErrRequestCanceled)}
	case core.ErrExecutionCancelled:
		return core.Failure{Code: string(core.ErrExecutionCancelled)}
	case core.ErrExecutionFailed, core.ErrInternal:
		return core.Failure{Code: string(core.ErrExecutionFailed)}
	case "":
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return core.Failure{
				Code:   string(core.ErrExecutionTimeout),
				Params: timeoutParams(nil, stage),
			}
		case errors.Is(err, context.Canceled):
			return core.Failure{Code: string(core.ErrExecutionCancelled)}
		default:
			return core.Failure{Code: string(fallback)}
		}
	default:
		return core.Failure{Code: string(fallback)}
	}
}

func timeoutParams(params map[string]any, stage core.ModelRequestStage) map[string]any {
	if stage != "" {
		return map[string]any{core.ErrParamStage: string(stage)}
	}
	return pickParams(params, core.ErrParamStage)
}

func pickParams(params map[string]any, keys ...string) map[string]any {
	if len(params) == 0 {
		return nil
	}
	var filtered map[string]any
	for _, key := range keys {
		value, ok := params[key]
		if !ok || value == nil {
			continue
		}
		if filtered == nil {
			filtered = make(map[string]any, len(keys))
		}
		filtered[key] = value
	}
	return filtered
}
