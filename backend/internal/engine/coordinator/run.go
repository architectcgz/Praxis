package coordinator

import (
	"context"
	"errors"
	"praxis/internal/agent"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/loop"
	runmodel "praxis/internal/engine/run"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/security"
	"praxis/internal/tools"
	"strings"
	"time"
)

func (r *Coordinator) StartRun(ctx context.Context, input StartRunInput, config RunConfig) (identity.RunID, error) {
	if err := r.enter(); err != nil {
		return "", err
	}
	defer r.running.Done()
	r.mu.Lock()
	err := r.mainRunAllowedLocked(nil)
	r.mu.Unlock()
	if err != nil {
		return "", err
	}
	prompt, err := r.hookDispatcher.BeforeUserInput(ctx, hook.UserInput{
		SessionID: input.SessionID,
		Prompt:    input.Prompt,
	})
	if err != nil {
		return "", err
	}
	if prompt != input.Prompt {
		prompt = strings.TrimSpace(prompt)
		if prompt == "" || len(prompt) > entry.MaxInputBytes {
			return "", errorcode.ErrInvalidValue
		}
	}
	unlock, err := r.lockSession(ctx, input.SessionID)
	if err != nil {
		return "", err
	}
	runtime, active, err := r.reserveMainRun(ctx, input.SessionID, config)
	if err != nil {
		unlock()
		return "", err
	}
	title, updatedAt := sessionmodel.TitleFromInput(prompt), time.Now().UTC()
	if err := r.sessionRecords.UpdateTitle(ctx, input.SessionID, "", title, updatedAt); err != nil {
		if !errors.Is(err, errorcode.ErrRequestConflict) {
			r.releaseMainRun(runtime, active)
			unlock()
			return "", err
		}
	} else {
		r.emitter.Emit(event.Event{
			Source: event.EventSource{SessionID: input.SessionID},
			Payload: event.SessionTitleChanged{
				Title:     title,
				UpdatedAt: updatedAt,
			},
		})
	}
	unlock()
	return r.prepareMainRun(ctx, runtime, active, input.SubmissionID, prompt, false)
}

// reserveMainRun 的调用方持有会话锁；配置已由服务层解析，准入期间不再读取应用配置。
func (r *Coordinator) reserveMainRun(ctx context.Context, id identity.SessionID, config RunConfig) (*sessionRuntime, *activeRun, error) {
	r.mu.Lock()
	err := r.mainRunAllowedLocked(r.sessions[id])
	r.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	runtime, err := r.loadSession(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// 会话加载跨越磁盘 I/O，必须重新确认期间的关闭与重载准入状态。
	if err := r.mainRunAllowedLocked(runtime); err != nil {
		return nil, nil, err
	}
	active := newActiveRun(ctx, runtime.session, runtime.projectPath, runtime.subagents, config)
	runtime.active = active
	return runtime, active, nil
}

func (r *Coordinator) mainRunAllowedLocked(runtime *sessionRuntime) error {
	if r.closed {
		return errCoordinatorClosed
	}
	if r.reloading || (runtime != nil && runtime.closing) {
		return errorcode.ErrRequestConflict
	}
	if runtime != nil && runtime.active != nil {
		return agent.ErrExecuting
	}
	return nil
}

// prepareMainRun 与报告续跑共用准备、结算和准入交接，准备期间不占用会话锁。
func (r *Coordinator) prepareMainRun(ctx context.Context, runtime *sessionRuntime, active *activeRun, submissionID identity.TaskID, prompt string, reports bool) (identity.RunID, error) {
	launched := false
	defer func() {
		if !launched {
			r.releaseMainRun(runtime, active)
		}
	}()
	prepareCtx, cancel := context.WithCancelCause(active.ctx)
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer stop()
	defer cancel(nil)
	run := runmodel.New(r.runDependencies, runmodel.Config{
		SourceTaskID: submissionID,
		Definition:   active.config.Definitions.Primary(),
		Model:        active.config.Model,
		Subagents:    runtime.subagents,
	}, runtime.session.BindHistory(identity.AgentID(runtime.sessionID)))
	r.mu.Lock()
	active.run = run
	r.mu.Unlock()
	var prepared bool
	var err error
	if reports {
		prepared, err = run.PrepareReports(prepareCtx)
	} else {
		prepared, err = run.Prepare(prepareCtx, prompt)
	}
	if err != nil {
		if prepared {
			if saveErr := run.SettlePreparation(prepareCtx, err); saveErr != nil {
				err = errorcode.ErrStorage.Wrap(errors.Join(err, saveErr))
			}
		}
		return "", err
	}
	unlock, err := r.lockSession(context.WithoutCancel(ctx), runtime.sessionID)
	if err == nil {
		r.mu.Lock()
		switch {
		case r.closed:
			err = errCoordinatorClosed
		case runtime.closing:
			err = errorcode.ErrRequestConflict
		case active.ctx.Err() != nil:
			err = context.Cause(active.ctx)
		case prepareCtx.Err() != nil:
			err = context.Cause(prepareCtx)
		default:
			r.launchLocked(run, active)
			launched = true
		}
		r.mu.Unlock()
		unlock()
		if launched {
			return run.ID(), nil
		}
	}
	var saveErr error
	if errors.Is(err, errCoordinatorClosed) || errors.Is(err, errorcode.ErrRequestConflict) {
		// 关闭标记可能先于取消信号到达，已准备的执行仍须保存取消终态。
		saveErr = run.Settle(active.ctx, entry.OutcomeInterrupted, entry.RunFailureCancelled, "")
	} else {
		saveErr = run.SettlePreparation(prepareCtx, err)
	}
	if saveErr != nil {
		err = errorcode.ErrStorage.Wrap(errors.Join(err, saveErr))
	}
	return "", err
}

func (r *Coordinator) releaseMainRun(runtime *sessionRuntime, active *activeRun) {
	r.mu.Lock()
	runtime.active = nil
	r.mu.Unlock()
	active.cancel(nil)
	close(active.done)
}

func (r *Coordinator) startReportRun(ctx context.Context, sessionID identity.SessionID, config RunConfig) error {
	if err := r.enter(); err != nil {
		return err
	}
	defer r.running.Done()
	unlock, err := r.lockSession(ctx, sessionID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	runtime := r.sessions[sessionID]
	if r.closed || r.reloading || runtime == nil || runtime.closing || runtime.active != nil || !runtime.subagents.HasFinalReports() {
		r.mu.Unlock()
		unlock()
		return nil
	}
	active := newActiveRun(ctx, runtime.session, runtime.projectPath, runtime.subagents, config)
	runtime.active = active
	r.mu.Unlock()
	unlock()
	_, err = r.prepareMainRun(ctx, runtime, active, "", "", true)
	return err
}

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
		discovery, catalog := tools.NewDiscovery(active.tools, extras)
		authorizer := r.approvals.ForRun(run, active.projectPath, func() security.ApprovalMode {
			return active.session.ApprovalMode(active.config.GlobalApprovalMode)
		}, runner.Provider)
		return discovery, r.tools.ForRun(run, active.projectPath, catalog, authorizer), nil
	})
	if err != nil {
		r.logger.Errorf("run failed run_id=%s: %v", run.ID(), err)
	}
	if !run.Main() {
		if active.onDone != nil {
			if callbackErr := active.onDone(); callbackErr != nil {
				err = errorcode.ErrStorage.Wrap(errors.Join(err, callbackErr))
			}
		}
		if errors.Is(err, errorcode.ErrStorage) {
			r.mu.Lock()
			main := r.sessions[run.SessionID()].active
			r.mu.Unlock()
			if main != nil {
				main.cancel(err)
			}
			r.emitStorageFailure(run.EventSource(""), err)
		}
		active.cancel(nil)
		active.subagents.CompleteSubagent(run.AgentID())
		r.emitter.Emit(event.Event{Source: run.EventSource(""), Payload: event.SubagentReleased{}})
		if !errors.Is(err, errorcode.ErrStorage) {
			if startErr := r.startReportRun(context.WithoutCancel(ctx), run.SessionID(), active.config); startErr != nil && !errors.Is(startErr, errCoordinatorClosed) {
				r.logger.Errorf("start subagent report run session_id=%s: %v", run.SessionID(), startErr)
			}
		}
		return
	}
	if cause := context.Cause(ctx); errors.Is(cause, errorcode.ErrStorage) {
		err = cause
	}
	if errors.Is(err, errorcode.ErrStorage) {
		r.emitStorageFailure(run.EventSource(""), err)
	}
	unlock, lockErr := r.lockSession(context.WithoutCancel(ctx), run.SessionID())
	r.mu.Lock()
	current := r.sessions[run.SessionID()]
	current.active = nil
	var next *activeRun
	if lockErr == nil && err == nil && run.Outcome() == entry.OutcomeCompleted && !errors.Is(context.Cause(ctx), errRunInterrupted) && !r.closed && !r.reloading && !current.closing && current.subagents.HasFinalReports() {
		next = newActiveRun(ctx, current.session, current.projectPath, current.subagents, active.config)
		current.active = next
	}
	r.mu.Unlock()
	if unlock != nil {
		unlock()
	}
	active.cancel(nil)
	if lockErr != nil {
		r.logger.Errorf("release main run session_id=%s: %v", run.SessionID(), lockErr)
	}
	if next != nil {
		if _, startErr := r.prepareMainRun(context.WithoutCancel(ctx), current, next, "", "", true); startErr != nil {
			r.logger.Errorf("prepare subagent report run session_id=%s: %v", run.SessionID(), startErr)
		}
	}
}

func (r *Coordinator) emitStorageFailure(source event.EventSource, err error) {
	r.logger.Errorf("session history storage failed session_id=%s run_id=%s: %v", source.SessionID, source.RunID, err)
	r.emitter.Emit(event.Event{
		Source:  source,
		Payload: event.ErrorOccurred{Message: "Session history could not be saved."},
	})
}
