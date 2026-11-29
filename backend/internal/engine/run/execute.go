package run

import (
	"context"
	"errors"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/modelcall"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/provider"
	"time"
)

const ErrInterrupted errorcode.Code = "run.interrupted"

// Prepare 提交 Run 和输入事实。返回值表示 RunPrepared 已写入历史。
func (r *Run) Prepare(ctx context.Context, prompt string) (bool, error) {
	prepareCtx, cancel := context.WithTimeout(ctx, r.deps.PrepareTimeout)
	defer cancel()
	ctx = prepareCtx
	if err := r.prepareEntry(ctx); err != nil {
		return false, err
	}
	var inputID identity.EntryID
	var authorKind entry.AuthorKind
	if r.Main() {
		inputID = identity.TaskInputEntryID(r.sourceTaskID)
		authorKind = entry.AuthorUser
	} else {
		inputID = identity.NewEntryID()
		authorKind = entry.AuthorAgent
	}
	stored, err := r.AppendEntry(ctx, entry.Entry{
		ID:         inputID,
		AuthorKind: authorKind,
		Payload: entry.Message{
			Role:    entry.RoleUser,
			Content: []entry.ContentBlock{entry.TextBlock{Text: prompt}},
		},
	})
	if err != nil {
		return true, err
	}
	r.input = stored
	r.deps.Emitter.Emit(event.Event{
		Source:  r.EventSource(""),
		Payload: event.EntriesAppended{Entries: []*entry.Entry{stored}},
	})
	if authorKind == entry.AuthorUser {
		commitCtx, cancelCommit := r.commitContext(ctx)
		defer cancelCommit()
		if hookErr := r.deps.HookDispatcher.UserInputCommitted(commitCtx, hook.EntryCommitted{
			Identity: runIdentity(r, ""),
			Entry:    *stored,
		}); hookErr != nil {
			r.deps.Logger.Errorf("user input committed hook failed: %v", hookErr)
		}
	}
	return true, nil
}

// PrepareReports 直接以真实报告准备主 Run，不创建用户任务或伪造用户输入。
func (r *Run) PrepareReports(ctx context.Context) (bool, error) {
	prepareCtx, cancel := context.WithTimeout(ctx, r.deps.PrepareTimeout)
	defer cancel()
	if err := r.prepareEntry(prepareCtx); err != nil {
		return false, err
	}
	return true, r.acceptReports(prepareCtx)
}

func (r *Run) prepareEntry(ctx context.Context) error {
	_, err := r.AppendEntry(ctx, entry.Entry{
		ID:        identity.NewEntryID(),
		CreatedAt: r.createdAt,
		Payload: entry.RunPrepared{
			AgentName:    r.definition.Name,
			DefinitionID: r.definition.ID,
			SourceTaskID: r.sourceTaskID,
		},
	})
	return err
}

// Execute 推进本次执行并提交终态，不接管独立子执行的收尾。
func (r *Run) Execute(ctx context.Context, toolExecutor ToolExecutor) (err error) {
	ctx, scope := r.deps.HookDispatcher.Start(ctx, hook.Operation{
		Identity: runIdentity(r, ""),
		Kind:     hook.OperationAgent,
		Name:     r.definition.ID.String(),
	})
	defer func() {
		scope.End(hook.Result{
			Outcome: string(r.Outcome()),
			Err:     err,
		})
	}()
	if err = ctx.Err(); err == nil {
		startCtx, cancel := r.commitContext(ctx)
		at := time.Now().UTC()
		_, saveErr := r.AppendEntry(startCtx, entry.Entry{
			ID:      identity.NewEntryID(),
			Payload: entry.RunStarted{At: at},
		})
		cancel()
		if saveErr != nil {
			err = storageFailure(saveErr)
		} else {
			r.deps.Emitter.Emit(event.Event{
				Source:  r.EventSource(""),
				Payload: event.RunStarted{StartedAt: at},
			})
			err = r.executeLoop(ctx, toolExecutor)
		}
	}
	if settleErr := r.settleExecution(ctx, err); settleErr != nil {
		return storageFailure(errors.Join(err, settleErr))
	}
	return err
}

func (r *Run) executeLoop(ctx context.Context, toolExecutor ToolExecutor) error {
	prepareCtx, cancelPrepare := context.WithTimeout(ctx, r.deps.PrepareTimeout)
	if hookErr := r.deps.HookDispatcher.RunStarted(prepareCtx, hook.RunEvent{Identity: runIdentity(r, "")}); hookErr != nil {
		r.deps.Logger.Errorf("run start hook failed: %v", hookErr)
	}
	prepareErr := prepareCtx.Err()
	cancelPrepare()
	if prepareErr != nil {
		return prepareErr
	}
	availableTools := newRunTools(r.tools)
	budget := &appcontext.Budget{}
	for {
		if _, err := r.acceptInstructions(ctx); err != nil {
			return err
		}
		if err := r.acceptReports(ctx); err != nil {
			return err
		}
		entries, err := r.loopEntries(ctx)
		if err != nil {
			return err
		}
		modelContext := r.buildContext(ctx, entries)
		loaded := availableTools.loadedTools(modelContext.LoadedTools())
		request := provider.Request{
			RunID:           r.id,
			PromptCacheKey:  r.SessionID().String(),
			Model:           r.model,
			Context:         modelContext,
			Tools:           availableTools.immediate,
			DeferredTools:   availableTools.deferred,
			LoadedTools:     loaded,
			MaxOutputTokens: r.model.MaxOutputTokens,
		}
		request.Context, err = r.compress(ctx, budget, toolExecutor, request)
		if err != nil {
			return modelcall.WrapModelError(err)
		}
		turnID := identity.NewTurnID()
		request.TurnID = turnID
		if _, err := r.AppendEntry(ctx, entry.Entry{
			ID:      identity.NewEntryID(),
			TurnID:  turnID,
			Payload: entry.TurnStarted{},
		}); err != nil {
			return err
		}
		r.deps.Emitter.Emit(event.Event{
			Source:  r.EventSource(turnID),
			Payload: event.TurnStarted{},
		})
		finished, turnErr := r.runTurn(ctx, budget, toolExecutor, request, availableTools, loaded)
		if err := r.finishTurn(ctx, turnID, turnErr); err != nil {
			return err
		}
		if turnErr != nil {
			return turnErr
		}
		if finished {
			delivered, err := r.finishInstructions(ctx)
			if err != nil {
				return err
			}
			if !delivered {
				break
			}
		}
	}
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	if _, err := r.AppendEntry(commitCtx, entry.Entry{
		ID:      identity.NewEntryID(),
		Payload: entry.RunEndingStarted{},
	}); err != nil {
		return storageFailure(err)
	}
	r.deps.Emitter.Emit(event.Event{
		Source:  r.EventSource(""),
		Payload: event.RunEnding{},
	})
	return nil
}

func (r *Run) commitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), r.deps.CommitTimeout)
}
