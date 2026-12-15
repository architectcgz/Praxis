package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"praxis/core"
	"praxis/internal/core/run/hook"
)

var (
	// 区分主/子精准用户停止与退出、关页或主子级联取消；子任务上下文由主任务派生，
	// 独立哨兵使主任务停止级联到子任务时自动归类为 execution_cancelled，不与子任务被精准停止混淆。
	errMainUserStopped     = errors.New("main run stopped by user")
	errSubagentUserStopped = errors.New("subagent run stopped by user")
	errExecutionCancelled  = errors.New("run cancelled by lifecycle")
	// 隔离内部模型阶段超时与外层调用方上下文超时，避免子 context.DeadlineExceeded 外泄至外层边界。
	errStageTimeout = errors.New("model stage exceeded timeout")
)

// settle 是正式 Run 的唯一终态出口。只有持久化确认过的累计才能发布给外部及后续任务。
func (r *Run) settle(err error) (core.RunOutcome, *core.Failure) {
	timing := r.span.End()
	stats := *r.stats.Load()
	totals := r.agent.Totals()
	nextTotals := totals
	nextTotals.AddRun(stats)
	summary := core.RunSummary{
		Outcome:    core.RunOutcomeCompleted,
		DurationMS: timing.DurationMS,
		Run:        stats,
	}
	state := core.AgentIdle
	if interrupted(r.ctx, err) {
		state = core.AgentInterrupted
		summary.Outcome = core.RunOutcomeInterrupted
		summary.Error = &core.Failure{Code: string(r.cancelCode())}
	} else if err != nil {
		state = core.AgentFailed
		summary.Outcome = core.RunOutcomeFailed
		summary.Error = new(runFailure(err, "", r.cancelCode(), core.ErrExecutionFailed))
		slog.Warn("run failed", "run", r.id, "code", summary.Error.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	_, writeErr := r.sess.AppendHistoryAndSync(ctx, r.agent, r.id, core.NewRunSummaryEntry(timing.FinishedAt, summary))
	cancel()
	if writeErr == nil {
		totals = nextTotals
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
	observe, stop := context.WithTimeout(context.Background(), commitTimeout)
	defer stop()
	r.deps.Hooks.AfterRun(observe, result)
	return summary.Outcome, summary.Error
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
	return !isStorageError(err) &&
		errors.Is(ctx.Err(), context.Canceled)
}

func isStorageError(err error) bool {
	switch core.CodeOf(err) {
	case core.ErrExecutionStorageError,
		core.ErrStorageError,
		core.ErrStorageCorrupted,
		core.ErrStorageIncompatibleVersion:
		return true
	default:
		return false
	}
}

// wrapCommitStorageError 保留底层已分类存储错误码，并将自派生提交超时隔离为存储失败，避免裸漏 DeadlineExceeded。
func wrapCommitStorageError(action string, commitCtx context.Context, err error) error {
	if commitCtx.Err() != nil {
		return core.NewError(core.ErrExecutionStorageError, nil, fmt.Errorf("%s timed out: %v", action, err))
	}
	if core.CodeOf(err) != "" {
		return fmt.Errorf("%s: %w", action, err)
	}
	return core.NewError(core.ErrExecutionStorageError, nil, fmt.Errorf("%s: %w", action, err))
}

func projectExecutionStorageError(err error) error {
	if core.CodeOf(err) == core.ErrExecutionStorageError {
		return err
	}
	return core.NewError(core.ErrExecutionStorageError, nil, unwrapErrorCode(err))
}

// escalateAttemptStorageError 在记录模型失败时遭遇落盘故障，将存储失败显式升级为主错并用 %v 保留原模型错诊断文本。
func escalateAttemptStorageError(writeErr, attemptErr error) error {
	if core.CodeOf(writeErr) == core.ErrExecutionStorageError {
		return fmt.Errorf("%w (model attempt failed: %v)", writeErr, attemptErr)
	}
	return core.NewError(
		core.ErrExecutionStorageError,
		nil,
		fmt.Errorf("%w (model attempt failed: %v)", unwrapErrorCode(writeErr), attemptErr),
	)
}

func unwrapErrorCode(err error) error {
	appErr, ok := errors.AsType[*core.Error](err)
	if !ok || appErr == nil {
		return err
	}
	if appErr.Cause != nil {
		return fmt.Errorf("%s: %w", appErr.Code, appErr.Cause)
	}
	return errors.New(string(appErr.Code))
}

// wrapHookError 放行 Dispatcher 返回的原生取消错与钩子自身的结构化错误码，仅将未分类普通钩子失败归入 ErrInternal。
func wrapHookError(err error) error {
	if _, isHookErr := errors.AsType[*hook.Error](err); !isHookErr {
		return err
	}
	if core.CodeOf(err) != "" {
		return err
	}
	return core.NewError(core.ErrInternal, nil, err)
}

// normalizeStageTimeout 在单次模型阶段收口：存储主错优先，其次外层取消/超时原样透传；
// 仅当本阶段自派生超时或底层返回 ErrExecutionTimeout 时，产出扁平的带 stage 参数的 ErrExecutionTimeout，
// 绝不嵌套 ErrExecutionTimeout -> ErrExecutionTimeout，也绝不外泄子 DeadlineExceeded。
func normalizeStageTimeout(
	parentCtx context.Context,
	stageCtx context.Context,
	stage core.ModelRequestStage,
	err error,
) error {
	if err == nil || isStorageError(err) {
		return err
	}
	if parentErr := parentCtx.Err(); parentErr != nil {
		if errors.Is(err, parentErr) && core.CodeOf(err) == "" {
			return err
		}
		return fmt.Errorf("%w (cause: %v)", parentErr, err)
	}
	if errors.Is(context.Cause(stageCtx), errStageTimeout) ||
		errors.Is(stageCtx.Err(), context.DeadlineExceeded) ||
		core.CodeOf(err) == core.ErrExecutionTimeout {
		return stageTimeoutError(stage, stageCtx, err)
	}
	return err
}

func stageTimeoutError(stage core.ModelRequestStage, stageCtx context.Context, err error) error {
	if appErr, ok := errors.AsType[*core.Error](err); ok && appErr != nil && appErr.Code == core.ErrExecutionTimeout {
		hasStage := stage == "" || (appErr.Params != nil && appErr.Params[core.ErrParamStage] == string(stage))
		if hasStage && !errors.Is(appErr.Cause, context.DeadlineExceeded) {
			return err
		}
		params := maps.Clone(appErr.Params)
		if stage != "" {
			if params == nil {
				params = make(map[string]any, 1)
			}
			params[core.ErrParamStage] = string(stage)
		}
		cause := appErr.Cause
		if errors.Is(cause, context.DeadlineExceeded) {
			cause = fmt.Errorf("%w: %v", stageTimeoutCause(stageCtx), cause)
		}
		return core.NewError(core.ErrExecutionTimeout, params, cause)
	}
	var params map[string]any
	if stage != "" {
		params = map[string]any{core.ErrParamStage: string(stage)}
	}
	return core.NewError(
		core.ErrExecutionTimeout,
		params,
		fmt.Errorf("%w: %v", stageTimeoutCause(stageCtx), err),
	)
}

func stageTimeoutCause(stageCtx context.Context) error {
	if stageCtx != nil {
		if cause := context.Cause(stageCtx); cause != nil && !errors.Is(cause, context.DeadlineExceeded) {
			return cause
		}
	}
	return errStageTimeout
}

// submitFailure 保留提交前未进入正式 Run 的组 A/B 错误映射（用于 run_not_started）。
func submitFailure(err error) core.Failure {
	if appErr, ok := errors.AsType[*core.Error](err); ok && appErr != nil && appErr.Code != "" {
		return core.Failure{
			Code:   string(appErr.Code),
			Params: maps.Clone(appErr.Params),
		}
	}
	switch {
	case errors.Is(err, errExecutionCancelled):
		return core.Failure{Code: string(core.ErrExecutionCancelled)}
	case errors.Is(err, errMainUserStopped), errors.Is(err, context.Canceled):
		return core.Failure{Code: string(core.ErrRequestCanceled)}
	case errors.Is(err, context.DeadlineExceeded):
		return core.Failure{Code: string(core.ErrRequestTimeout)}
	default:
		return core.Failure{Code: string(core.ErrInternal)}
	}
}

// runFailure 是正式运行与模型尝试失败的唯一冻结契约出口，将内部错误单点投影为组 C 错误码与白名单参数。
func runFailure(
	err error,
	stage core.ModelRequestStage,
	cancelCode core.ErrorCode,
	fallback core.ErrorCode,
) core.Failure {
	if appErr, ok := errors.AsType[*core.Error](err); ok && appErr != nil && appErr.Code != "" {
		switch appErr.Code {
		case core.ErrExecutionTimeout:
			return core.Failure{
				Code:   string(core.ErrExecutionTimeout),
				Params: timeoutParams(appErr.Params, stage),
			}
		case core.ErrExecutionProviderError:
			return core.Failure{
				Code:   string(core.ErrExecutionProviderError),
				Params: pickParams(appErr.Params, core.ErrParamHTTPStatus, core.ErrParamReason),
			}
		case core.ErrConfigurationInvalid:
			return core.Failure{
				Code:   string(core.ErrExecutionProviderError),
				Params: pickParams(appErr.Params, core.ErrParamReason),
			}
		case core.ErrExecutionResourceLimit:
			return core.Failure{
				Code:   string(core.ErrExecutionResourceLimit),
				Params: pickParams(appErr.Params, core.ErrParamLimit),
			}
		case core.ErrExecutionStorageError,
			core.ErrStorageError,
			core.ErrStorageCorrupted,
			core.ErrStorageIncompatibleVersion:
			return core.Failure{Code: string(core.ErrExecutionStorageError)}
		case core.ErrExecutionContractError,
			core.ErrExecutionInterrupted,
			core.ErrRequestCanceled,
			core.ErrExecutionCancelled:
			return core.Failure{Code: string(appErr.Code)}
		case core.ErrExecutionFailed, core.ErrInternal:
			return core.Failure{Code: string(core.ErrExecutionFailed)}
		default:
			return core.Failure{Code: string(fallback)}
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return core.Failure{
			Code:   string(core.ErrExecutionTimeout),
			Params: timeoutParams(nil, stage),
		}
	case errors.Is(err, context.Canceled):
		if cancelCode == "" {
			cancelCode = core.ErrExecutionCancelled
		}
		return core.Failure{Code: string(cancelCode)}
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
