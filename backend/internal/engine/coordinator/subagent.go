package coordinator

import (
	"context"
	"errors"
	"fmt"
	"praxis/internal/agent"
	runmodel "praxis/internal/engine/run"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/tools"
)

func (s *Coordinator) ListSubagentDefinitions(env tools.Environment) ([]agent.AgentDefinition, error) {
	active, err := s.callingMainRun(env)
	if err != nil {
		return nil, err
	}
	return active.config.Definitions.Delegatable(), nil
}

func (s *Coordinator) StartSubagent(ctx context.Context, env tools.Environment, assignment tools.SubagentAssignment) (tools.SubagentIDs, error) {
	parentActive, err := s.callingMainRun(env)
	if err != nil {
		return tools.SubagentIDs{}, err
	}
	parent := parentActive.run
	definitions := parentActive.config.Definitions
	definition := definitions.Delegate()
	if assignment.DefinitionID != "" {
		var ok bool
		definition, ok = definitions.DelegatableByID(assignment.DefinitionID)
		if !ok {
			return tools.SubagentIDs{}, fmt.Errorf("agent definition %q does not exist or cannot be delegated", assignment.DefinitionID)
		}
	}
	delegated, err := parentActive.config.Tools.ValidateDelegation(assignment.AllowedTools)
	if err != nil {
		return tools.SubagentIDs{}, err
	}
	agentID := identity.NewAgentID()
	active := newActiveRun(ctx, parentActive.session, parentActive.projectPath, parentActive.subagents, parentActive.config)
	s.mu.Lock()
	runtime := s.sessions[parent.SessionID()]
	if s.closed || runtime.closing || parentActive.ctx.Err() != nil {
		s.mu.Unlock()
		s.releaseFailedChild(active)
		return tools.SubagentIDs{}, fmt.Errorf("parent execution or session is closing")
	}
	err = active.subagents.ReserveSubagent(runmodel.SubagentHandle{
		AgentID: agentID,
		Cancel:  active.cancel,
		Done:    active.done,
	}, s.activeSubagents)
	s.mu.Unlock()
	if err != nil {
		s.releaseFailedChild(active)
		return tools.SubagentIDs{}, err
	}
	created := false
	prepared := false
	launched := false
	defer func() {
		if launched {
			return
		}
		if created && !prepared {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.runDependencies.SettleTimeout)
			if err := active.session.RemoveSubagent(cleanupCtx, agentID); err != nil {
				s.logger.Errorf("remove unprepared subagent %s: %v", agentID, err)
			}
			cancel()
		}
		s.releaseFailedChild(active)
		active.subagents.ReleaseSubagent(agentID)
	}()

	prepareCtx, cancelPrepare := context.WithTimeout(active.ctx, s.runDependencies.PrepareTimeout)
	defer cancelPrepare()
	if err := active.session.CreateSubagent(prepareCtx, agentID); err != nil {
		if active.ctx.Err() != nil && errors.Is(err, active.ctx.Err()) {
			return tools.SubagentIDs{}, err
		}
		err = errorcode.ErrStorage.Wrap(err)
		parent.Cancel(err)
		return tools.SubagentIDs{}, err
	}
	created = true

	child := runmodel.New(s.runDependencies, runmodel.Config{
		ParentRunID:  parent.ID(),
		ParentCallID: env.CallID,
		Definition:   definition,
		Model:        parent.Model(),
		Provider:     parentActive.config.Provider,
		Tools:        append(delegated, s.systemTools.SystemTools(tools.Subagent)...),
		Subagents:    active.subagents,
	}, active.session.BindHistory(agentID))
	prepared, err = child.Prepare(prepareCtx, assignment.Task)
	if err != nil {
		if prepared {
			if saveErr := child.SettlePreparation(active.ctx, err); saveErr != nil {
				err = errorcode.ErrStorage.Wrap(errors.Join(err, saveErr))
			}
		}
		if errors.Is(err, errorcode.ErrStorage) {
			parent.Cancel(err)
		}
		return tools.SubagentIDs{}, err
	}
	active.subagents.AttachSubagent(runmodel.SubagentHandle{
		AgentID: agentID,
		Run:     child,
		Cancel:  active.cancel,
		Done:    active.done,
	})
	active.onDone = func() error {
		if !child.TerminalSaved() {
			return errorcode.ErrStorage.Wrap(fmt.Errorf("subagent %s did not save its terminal result", agentID))
		}
		return active.subagents.AcceptSubagentResult(context.WithoutCancel(active.ctx), child.ResultForParent())
	}

	s.mu.Lock()
	switch {
	case s.closed:
		err = errCoordinatorClosed
	case runtime.closing:
		err = errorcode.ErrRequestConflict
	case active.ctx.Err() != nil:
		err = context.Cause(active.ctx)
	}
	if err != nil {
		s.mu.Unlock()
		saveErr := child.Settle(active.ctx, entry.OutcomeInterrupted, entry.RunFailureCancelled, "")
		return tools.SubagentIDs{}, errors.Join(err, saveErr)
	}
	child.BindCancellation(active.cancel)
	// 关闭等待须在解锁前登记，启动事件须在子执行开始前发布。
	s.running.Add(1)
	s.mu.Unlock()
	launched = true
	s.emitter.Emit(event.Event{
		Source: child.EventSource(""),
		Payload: event.SubagentStarted{
			Name:          definition.Name,
			CreatedAt:     child.CreatedAt(),
			Entries:       child.Entries(),
			ParentAgentID: parent.AgentID(),
			ParentRunID:   parent.ID(),
			CallID:        env.CallID,
		},
	})
	go func() {
		defer s.running.Done()
		s.run(active.ctx, child, active)
	}()
	return tools.SubagentIDs{AgentID: agentID, RunID: child.ID()}, nil
}

func (s *Coordinator) WaitSubagents(ctx context.Context, env tools.Environment, ids []identity.AgentID, all bool) ([]runmodel.SubagentReport, error) {
	active, err := s.callingMainRun(env)
	if err != nil {
		return nil, err
	}
	// 等待状态通过 Run 通道交接；此处已释放协调器锁，等待与收尾均不得持锁。
	active.run.BeginWaiting()
	defer active.run.EndWaiting()
	return active.subagents.WaitSubagents(ctx, ids, all)
}

func (s *Coordinator) SendToSubagent(ctx context.Context, env tools.Environment, id identity.AgentID, text string) (identity.EntryID, error) {
	active, err := s.callingMainRun(env)
	if err != nil {
		return "", err
	}
	return active.subagents.SendToSubagent(ctx, id, text)
}

func (s *Coordinator) CancelSubagent(env tools.Environment, id identity.AgentID) error {
	active, err := s.callingMainRun(env)
	if err != nil {
		return err
	}
	return active.subagents.CancelSubagent(id)
}

func (s *Coordinator) ReportToParent(ctx context.Context, env tools.Environment, text string) error {
	s.mu.Lock()
	runtime := s.sessions[env.SessionID]
	var child *runmodel.Run
	if runtime != nil {
		child = runtime.subagents.ActiveRun(env.AgentID, env.RunID)
	}
	s.mu.Unlock()
	if child == nil {
		return fmt.Errorf("caller does not belong to an active subagent execution in this session")
	}
	return child.ReportToParent(ctx, text)
}

// callingMainRun 在索引锁内校验调用归属，返回后只借用执行依赖与生命周期句柄。
func (s *Coordinator) callingMainRun(env tools.Environment) (*activeRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runtime := s.sessions[env.SessionID]
	if runtime == nil || runtime.active == nil {
		return nil, fmt.Errorf("caller does not belong to an active main execution in this session")
	}
	active := runtime.active
	if active.run == nil || active.run.ID() != env.RunID || active.run.AgentID() != env.AgentID {
		return nil, fmt.Errorf("caller does not belong to the active main execution in this session")
	}
	return active, nil
}

func (s *Coordinator) releaseFailedChild(active *activeRun) {
	active.cancel(nil)
	close(active.done)
}
