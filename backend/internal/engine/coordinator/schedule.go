package coordinator

import (
	"context"
	"errors"
	runmodel "praxis/internal/engine/run"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/task"
)

func (r *Coordinator) schedule(ctx context.Context, sessionID identity.SessionID) error {
	input, runtime, active, err := r.claimMainRun(ctx, sessionID)
	if err != nil || active == nil {
		return err
	}
	return r.startNext(ctx, input, runtime, active)
}

func (r *Coordinator) claimMainRun(ctx context.Context, sessionID identity.SessionID) (*task.Task, *sessionRuntime, *activeRun, error) {
	unlock, err := r.lockSession(ctx, sessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	defer unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.claimMainRunLocked(ctx, sessionID)
}

// claimMainRunLocked 在会话锁和 mu 下领取主执行；input 为 nil 表示由报告直接触发。
func (r *Coordinator) claimMainRunLocked(ctx context.Context, sessionID identity.SessionID) (*task.Task, *sessionRuntime, *activeRun, error) {
	runtime := r.sessions[sessionID]
	if r.closed || runtime == nil || runtime.closing {
		return nil, nil, nil, errCoordinatorClosed
	}
	if runtime.active != nil {
		return nil, nil, nil, nil
	}
	var input *task.Task
	if next, ok := runtime.queue.Next(); ok {
		input = new(next)
	} else if runtime.queue.Paused() || !runtime.subagents.HasFinalReports() {
		return nil, nil, nil, nil
	}
	active := newActiveRun(ctx, runtime.session, runtime.projectPath, runtime.subagents)
	runtime.active = active
	return input, runtime, active, nil
}

func (r *Coordinator) startNext(ctx context.Context, input *task.Task, runtime *sessionRuntime, active *activeRun) error {
	prepareCtx, cancel := context.WithCancelCause(active.ctx)
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer stop()
	defer cancel(nil)

	run, config, err := r.newMainRun(input, runtime)
	if err != nil {
		return r.finishMainStart(input, runtime, active, true, err)
	}
	r.mu.Lock()
	active.run = run
	r.mu.Unlock()
	var prepared bool
	if input != nil {
		prepared, err = run.Prepare(prepareCtx, input.Prompt)
	} else {
		prepared, err = run.PrepareReports(prepareCtx)
	}
	if err != nil {
		canceled := errors.Is(err, context.Canceled) && errors.Is(context.Cause(prepareCtx), runmodel.ErrInterrupted)
		if prepared {
			if saveErr := run.SettlePreparation(prepareCtx, err); saveErr != nil {
				return r.finishMainStart(input, runtime, active, false, errorcode.ErrStorage.Wrap(errors.Join(err, saveErr)))
			}
		}
		if canceled {
			return r.finishMainStart(input, runtime, active, false, nil)
		}
		return r.finishMainStart(input, runtime, active, !prepared, err)
	}
	unlock, err := r.lockSession(context.WithoutCancel(ctx), runtime.sessionID)
	if err == nil {
		r.mu.Lock()
		if input != nil {
			runtime.queue.Complete(*input)
		}
		active.config = config
		switch {
		case active.ctx.Err() != nil:
			err = context.Cause(active.ctx)
		case runtime.closing:
			err = errorcode.ErrRequestConflict
		default:
			err = r.launchLocked(run, active)
		}
		var notification event.Event
		if err == nil {
			notification = taskQueueEvent(runtime)
		}
		r.mu.Unlock()
		unlock()
		if err == nil {
			if input == nil {
				r.logger.Infof("main run started for subagent reports session_id=%s run_id=%s", runtime.sessionID, run.ID())
			}
			r.emitter.Emit(notification)
			return nil
		}
	}
	var saveErr error
	if errors.Is(err, errCoordinatorClosed) || errors.Is(err, errorcode.ErrRequestConflict) {
		// 关闭标记可能先于取消信号到达；此时未启动的 Run 仍按关闭取消结算。
		saveErr = run.Settle(active.ctx, entry.OutcomeInterrupted, entry.RunFailureCancelled, "")
	} else {
		saveErr = run.SettlePreparation(active.ctx, err)
	}
	if saveErr != nil {
		err = errorcode.ErrStorage.Wrap(errors.Join(err, saveErr))
	}
	return r.finishMainStart(input, runtime, active, false, err)
}

func (r *Coordinator) finishMainStart(input *task.Task, runtime *sessionRuntime, active *activeRun, retry bool, err error) error {
	storageFailed := errors.Is(err, errorcode.ErrStorage)
	// 必须释放占位；该内存状态不依赖可能已超时的会话锁。
	r.mu.Lock()
	if storageFailed {
		runtime.queue.Pause()
	}
	if input != nil {
		if retry {
			runtime.queue.Retry(*input)
		} else {
			runtime.queue.Complete(*input)
		}
	}
	runtime.active = nil
	notification := taskQueueEvent(runtime)
	r.mu.Unlock()
	active.cancel(nil)
	close(active.done)
	r.emitter.Emit(notification)
	if storageFailed {
		r.emitQueueStorageFailure(runtime.sessionID, err)
	}
	return err
}

func (r *Coordinator) newMainRun(input *task.Task, runtime *sessionRuntime) (*runmodel.Run, *sessionmodel.Configuration, error) {
	config, model, err := runtime.session.RunConfiguration()
	if err != nil {
		return nil, nil, err
	}
	var taskID identity.TaskID
	if input != nil {
		taskID = input.ID
	}
	agentID := identity.AgentID(runtime.sessionID)
	run := runmodel.New(r.runDependencies, runmodel.Config{
		SourceTaskID: taskID,
		Definition:   config.Definitions.Primary(),
		Model:        model,
		Subagents:    runtime.subagents,
	}, runtime.session.BindHistory(agentID))
	return run, config, nil
}
