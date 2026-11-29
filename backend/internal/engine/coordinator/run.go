package coordinator

import (
	"context"
	"errors"
	"praxis/internal/engine/loop"
	runmodel "praxis/internal/engine/run"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/task"
	"praxis/internal/tools"
)

func (r *Coordinator) run(ctx context.Context, run *runmodel.Run, active *activeRun) {
	defer func() {
		close(active.done)
		if !run.Main() {
			active.subagents.WakeSubagentWaiters()
		}
	}()
	runner := *r.loop
	runner.Provider = active.config.Provider
	err := run.Execute(ctx, &runner, func(_ context.Context) (*tools.Discovery, loop.ToolExecutor, error) {
		role := tools.Subagent
		if run.Main() {
			role = tools.MainAgent
		}
		extras := r.systemTools.SystemTools(role)
		discovery, catalog := tools.NewDiscovery(active.config.Tools, extras)
		authorizer := r.approvals.ForRun(run, active.projectPath, active.session.ApprovalMode, runner.Provider)
		return discovery, r.tools.ForRun(run, active.projectPath, catalog, authorizer), nil
	})
	if err != nil {
		r.logger.Errorf("run failed run_id=%s: %v", run.ID(), err)
	}
	if !run.Main() {
		if active.onDone != nil {
			if callbackErr := active.onDone(); callbackErr != nil {
				r.logger.Errorf("deliver subagent result: %v", callbackErr)
				err = errorcode.ErrStorage.Wrap(errors.Join(err, callbackErr))
			}
		}
		if errors.Is(err, errorcode.ErrStorage) {
			r.pauseSessionForStorage(run.SessionID(), err)
		}
		active.cancel(nil)
		active.subagents.CompleteSubagent(run.AgentID())
		r.emitter.Emit(event.Event{Source: run.EventSource(""), Payload: event.SubagentReleased{}})
		if !errors.Is(err, errorcode.ErrStorage) {
			if scheduleErr := r.schedule(context.WithoutCancel(ctx), run.SessionID()); scheduleErr != nil && !errors.Is(scheduleErr, errCoordinatorClosed) {
				r.logger.Errorf("schedule subagent report session_id=%s: %v", run.SessionID(), scheduleErr)
			}
		}
		return
	}
	queueCtx := context.WithoutCancel(ctx)
	unlock, lockErr := r.lockSession(queueCtx, run.SessionID())
	storageErr := err
	if cause := context.Cause(ctx); errors.Is(cause, errorcode.ErrStorage) {
		storageErr = cause
	}
	storageFailed := errors.Is(storageErr, errorcode.ErrStorage)
	pauseQueue := storageFailed || lockErr != nil
	// 交接失败仍须释放占位，并暂停队列，避免后续任务在未暂停状态下停滞。
	r.mu.Lock()
	current := r.sessions[run.SessionID()]
	current.active = nil
	var notification event.Event
	if pauseQueue {
		current.queue.Pause()
		notification = taskQueueEvent(current)
	}
	var next *activeRun
	var runtime *sessionRuntime
	var input *task.Task
	scheduleErr := lockErr
	if lockErr == nil && err == nil && run.Outcome() == entry.OutcomeCompleted && !errors.Is(context.Cause(active.ctx), runmodel.ErrInterrupted) {
		input, runtime, next, scheduleErr = r.claimMainRunLocked(queueCtx, run.SessionID())
	}
	r.mu.Unlock()
	if unlock != nil {
		unlock()
	}
	active.cancel(nil)
	if pauseQueue {
		r.emitter.Emit(notification)
	}
	if storageFailed {
		r.emitQueueStorageFailure(run.SessionID(), storageErr)
	}
	if next != nil {
		scheduleErr = r.startNext(queueCtx, input, runtime, next)
	}
	if scheduleErr != nil {
		r.logger.Errorf("prepare queued task session=%s: %v", run.SessionID(), scheduleErr)
	}
}

// pauseSessionForStorage 处理独立子执行的存储失败，不依赖创建者 Run 是否仍存在。
func (r *Coordinator) pauseSessionForStorage(sessionID identity.SessionID, err error) {
	r.mu.Lock()
	runtime := r.sessions[sessionID]
	runtime.queue.Pause()
	active := runtime.active
	notification := taskQueueEvent(runtime)
	r.mu.Unlock()
	if active != nil {
		active.cancel(err)
	}
	r.emitter.Emit(notification)
	r.emitQueueStorageFailure(sessionID, err)
}

func (r *Coordinator) emitQueueStorageFailure(sessionID identity.SessionID, err error) {
	r.emitter.Emit(event.Event{
		Source:  event.EventSource{SessionID: sessionID},
		Payload: event.TaskQueueStorageFailed{Message: err.Error()},
	})
}
