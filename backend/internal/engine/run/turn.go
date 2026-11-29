package run

import (
	"context"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/modelcall"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

func (r *Run) runTurn(
	ctx context.Context,
	budget *appcontext.Budget,
	toolExecutor ToolExecutor,
	request provider.Request,
	availableTools *runTools,
	loaded []tools.ToolName,
) (finished bool, err error) {
	turnID := request.TurnID
	source := r.EventSource(turnID)
	iteration := hook.Iteration{Identity: runIdentity(r, turnID)}
	iteration.OperationID = identity.NewOperationID()
	if hookErr := r.deps.HookDispatcher.BeforeIteration(ctx, iteration); hookErr != nil {
		return false, errorcode.ErrInternal.Wrap(hookErr)
	}
	var stopReason provider.StopReason

	defer func() {
		commitCtx, cancel := r.commitContext(ctx)
		defer cancel()
		if hookErr := r.deps.HookDispatcher.AfterIteration(commitCtx, hook.IterationResult{
			Iteration:  iteration,
			StopReason: stopReason,
			Err:        err,
		}); hookErr != nil {
			r.deps.Logger.Errorf("after iteration hook failed: %v", hookErr)
		}
	}()
	r.deps.Logger.Infof("provider request prepared run_id=%s model=%s contextEntries=%d turn_id=%s", r.id, r.model.ModelID, len(request.Context.Entries), turnID)
	response, err := r.request(ctx, budget, request, entry.ModelRequestIteration)
	stopReason = response.StopReason
	if err != nil {
		return false, modelcall.WrapModelError(err)
	}

	calls := r.prepareToolCalls(turnID, response.ToolCalls())
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	stored, inserted, err := r.AppendEntry(commitCtx, entry.Entry{
		ID:         identity.NewEntryID(),
		TurnID:     turnID,
		AuthorKind: entry.AuthorAgent,
		Payload: entry.Message{
			Role:    entry.RoleAssistant,
			Content: response.Blocks(),
			Response: &entry.ModelResponse{
				RequestID:  response.RequestID,
				StopReason: string(stopReason),
				Timing:     response.Timing,
			},
		},
	})
	if err != nil {
		return false, storageFailure(err)
	}
	r.deps.Emitter.Emit(event.Event{
		Source:  source,
		Payload: event.EntriesAppended{Entries: []*entry.Entry{stored}},
	})
	finished = len(calls) == 0 && (stopReason == provider.StopCompleted || stopReason == provider.StopSequence)
	if inserted {
		committed := hook.EntryCommitted{Identity: runIdentity(r, turnID), Entry: *stored}
		if hookErr := r.deps.HookDispatcher.AssistantCommitted(commitCtx, committed); hookErr != nil {
			r.deps.Logger.Errorf("assistant committed hook failed: %v", hookErr)
		}
		if finished {
			if hookErr := r.deps.HookDispatcher.FinalOutputCommitted(commitCtx, committed); hookErr != nil {
				r.deps.Logger.Errorf("final output committed hook failed: %v", hookErr)
			}
		}
	}
	cancel()
	if finished {
		return true, nil
	}
	for _, call := range calls {
		r.deps.Emitter.Emit(event.Event{
			Source: source,
			Payload: event.ToolCall{
				CallID:    call.CallID,
				Name:      string(call.Name),
				Arguments: call.Arguments,
			},
		})
	}
	return false, r.runToolCalls(ctx, budget, toolExecutor, calls, availableTools, loaded)
}

// finishTurn 在执行取消后仍提交本轮结束事实，保存成功后才发布通知。
func (r *Run) finishTurn(ctx context.Context, turnID identity.TurnID, turnErr error) error {
	var ending entry.Payload = entry.TurnCompleted{}
	var notification event.Payload = event.TurnCompleted{}
	if turnErr != nil {
		if ctx.Err() != nil {
			ending, notification = entry.TurnInterrupted{}, event.TurnInterrupted{}
		} else {
			ending, notification = entry.TurnFailed{}, event.TurnFailed{}
		}
	}
	commitCtx, cancel := r.commitContext(ctx)
	_, _, err := r.AppendEntry(commitCtx, entry.Entry{
		ID:      identity.NewEntryID(),
		TurnID:  turnID,
		Payload: ending,
	})
	cancel()
	if err != nil {
		return storageFailure(err)
	}
	r.deps.Emitter.Emit(event.Event{
		Source:  r.EventSource(turnID),
		Payload: notification,
	})
	return nil
}

// request 仅为普通迭代启用工具、预算校准和回答增量通知。
func (r *Run) request(ctx context.Context, budget *appcontext.Budget, request provider.Request, kind entry.ModelRequestKind) (modelcall.Response, error) {
	call := modelcall.Call{
		Provider:     r.provider,
		Request:      request,
		Kind:         kind,
		SessionID:    r.sessionID,
		AgentID:      r.AgentID(),
		SourceTaskID: r.sourceTaskID,
		AppendEntry:  r.AppendEntry,
	}
	if kind == entry.ModelRequestIteration {
		call.AllowTools = true
		call.Budget = budget
		call.Prepare = func(req provider.Request) (provider.Request, error) {
			return r.remindContextBudget(req, budget)
		}
		source := r.EventSource(request.TurnID)
		call.OnProviderEvent = func(delta provider.Event) {
			var payload event.Payload
			switch delta.Kind {
			case provider.StreamTextDelta:
				payload = event.TextDelta{Text: delta.Text}
			case provider.StreamThinkingDelta:
				payload = event.ThinkingDelta{Text: delta.Text}
			default:
				return
			}
			r.deps.Emitter.Emit(event.Event{Source: source, Payload: payload})
		}
	}
	return r.deps.ModelCaller.Do(ctx, call)
}
