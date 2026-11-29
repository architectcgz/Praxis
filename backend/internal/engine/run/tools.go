package run

import (
	"cmp"
	"context"
	"errors"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/entry"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/provider"
	"praxis/internal/tools"
	"slices"
	"sync"
	"sync/atomic"
)

// ToolExecutor 完成授权、执行与输出边界控制；Run 提交回执后再调用后置 Hook。
type ToolExecutor interface {
	Execute(context.Context, entry.ToolCall, tools.Tool, entry.AppendEntry) (toolexecution.CallResult, error)
	SpillResult(tools.ToolResult) (tools.ToolResult, error)
}

func (r *Run) prepareToolCalls(turnID identity.TurnID, values []provider.ToolCall) []entry.ToolCall {
	calls := make([]entry.ToolCall, 0, len(values))
	for _, call := range values {
		calls = append(calls, entry.ToolCall{
			CallKey: tools.CallKey{
				RunID:  r.id,
				CallID: call.ID,
			},
			SessionID: r.sessionID,
			AgentID:   r.AgentID(),
			TurnID:    turnID,
			Name:      call.Name,
			Arguments: call.Arguments,
		})
	}
	return calls
}

// runToolCalls 用只读批次和修改屏障执行，完成顺序只影响通知，全部回执按声明顺序一次保存。
func (r *Run) runToolCalls(
	ctx context.Context,
	budget *appcontext.Budget,
	toolExecutor ToolExecutor,
	calls []entry.ToolCall,
	availableTools *runTools,
	loaded []tools.ToolName,
) error {
	if len(calls) == 0 {
		return nil
	}
	turnID := calls[0].TurnID
	source := r.EventSource(turnID)
	batchCtx, cancelBatch := context.WithCancel(ctx)
	defer cancelBatch()
	outcomes := make([]toolexecution.CallResult, len(calls))
	failures := make([]error, len(calls))
	completed := make([]bool, len(calls))
	var executionErr error
	r.executeTools(func(submitEntry entry.AppendEntry) {
		execute := func(index int) {
			call := calls[index]
			if tool, ok := availableTools.resolve(call.Name, loaded); ok {
				//写入时机发生在执行过程中，不能等结果返回后再写入，否则可能会丢失模型请求信息（这条限于auto模式下）
				outcomes[index], failures[index] = toolExecutor.Execute(batchCtx, call, tool, submitEntry)
			} else {
				outcomes[index].ToolResult = tools.NewToolError("tool_not_available", "The requested tool is unavailable in this request. Use list_tools to inspect authorized tools and load_tools to load deferred tools for the next request.")
			}
			if failures[index] != nil {
				cancelBatch()
			}
			completed[index] = true
			result := outcomes[index].ToolResult
			if failures[index] != nil && result.Payload == "" {
				result = tools.NewToolError("tool_execution_failed", failures[index].Error())
				outcomes[index].ToolResult = result
			}
			r.deps.Emitter.Emit(event.Event{
				Source: source,
				Payload: event.ToolResult{
					CallID:  call.CallID,
					Result:  result.Payload,
					IsError: result.ErrorClass != "",
					Timing:  outcomes[index].Timing,
				},
			})
		}
		for index := 0; index < len(calls); {
			if err := ctx.Err(); err != nil {
				executionErr = err
				break
			}
			end := index + 1
			//只读工具可以并发执行，需要修改的工具必须按顺序执行
			if availableTools.isReadOnly(calls[index].Name, loaded) {
				for end < len(calls) && availableTools.isReadOnly(calls[end].Name, loaded) {
					end++
				}
				var group sync.WaitGroup
				var next atomic.Int64
				for range min(end-index, r.deps.ReadOnlyParallelism) {
					group.Go(func() {
						for batchCtx.Err() == nil {
							current := index + int(next.Add(1)) - 1
							if current >= end {
								return
							}
							execute(current)
						}
					})
				}
				group.Wait()
			} else {
				execute(index)
			}
			for _, err := range failures[index:end] {
				executionErr = errors.Join(executionErr, err)
			}
			if executionErr != nil {
				break
			}
			index = end
		}
	})
	for index := range calls {
		if !completed[index] {
			outcomes[index].ToolResult = tools.NewToolError("tool_interrupted", "The execution exited before a reliable tool result was available.")
		}
	}
	if err := r.boundToolResults(ctx, budget, toolExecutor, availableTools, outcomes); err != nil {
		executionErr = errors.Join(executionErr, err)
	}
	content := make([]entry.ContentBlock, len(calls))
	for index, call := range calls {
		result := outcomes[index]
		content[index] = entry.ToolResultBlock{
			CallID:      call.CallID,
			Name:        call.Name,
			Text:        result.ToolResult.Payload,
			IsError:     result.ToolResult.ErrorClass != "",
			Timing:      result.Timing,
			LoadedTools: result.ToolResult.LoadedTools,
		}
	}
	value := entry.Entry{
		ID:         identity.NewEntryID(),
		TurnID:     turnID,
		AuthorKind: entry.AuthorTool,
		Payload: entry.Message{
			Role:    entry.RoleTool,
			Content: content,
		},
	}
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	stored, inserted, err := r.AppendEntry(commitCtx, value)
	if err != nil {
		return storageFailure(errors.Join(executionErr, err))
	}
	r.deps.Emitter.Emit(event.Event{
		Source:  source,
		Payload: event.EntriesAppended{Entries: []*entry.Entry{stored}},
	})
	if inserted {
		for index, result := range outcomes {
			if result.OperationID == "" {
				continue
			}
			hookIdentity := runIdentity(r, turnID)
			hookIdentity.OperationID = result.OperationID
			if err := r.deps.HookDispatcher.AfterToolExecution(commitCtx, hook.ToolExecutionResult{
				ToolExecution: hook.ToolExecution{
					Identity:  hookIdentity,
					Call:      calls[index],
					Arguments: string(result.Arguments),
				},
				Result: result.ToolResult,
				Err:    result.Err,
			}); err != nil {
				r.deps.Logger.Errorf("after tool execution hook failed: %v", err)
			}
		}
	}
	return executionErr
}

// boundToolResults 在正式回执创建前共享整组预算，优先转存最大的结果，不截断结构化内容。
func (r *Run) boundToolResults(
	ctx context.Context,
	budget *appcontext.Budget,
	toolExecutor ToolExecutor,
	availableTools *runTools,
	results []toolexecution.CallResult,
) error {
	readCtx, cancel := r.commitContext(ctx)
	defer cancel()
	entries, err := r.loopEntries(readCtx)
	if err != nil {
		return storageFailure(err)
	}
	modelContext := appcontext.ModelContextFromEntries(r.definition.Instructions, entries)
	nextLoaded := modelContext.LoadedTools()
	for _, result := range results {
		if result.ToolResult.ErrorClass == "" {
			nextLoaded = append(nextLoaded, result.ToolResult.LoadedTools...)
		}
	}
	request := provider.Request{
		Context:         modelContext,
		Model:           r.model,
		Tools:           availableTools.immediate,
		DeferredTools:   availableTools.deferred,
		LoadedTools:     availableTools.loadedTools(nextLoaded),
		MaxOutputTokens: r.model.MaxOutputTokens,
	}
	input, err := r.deps.ModelCaller.EstimateRequestTokens(request, budget)
	if err != nil {
		return err
	}
	margin := r.deps.CompressionPolicy.Margin(r.model.ContextWindow)
	resultBudget := max(0, r.model.ContextWindow-r.model.MaxOutputTokens-margin-input)
	sizes := make([]int, len(results))
	order := make([]int, len(results))
	total := 0
	for i, result := range results {
		sizes[i] = appcontext.EstimateTokens(result.ToolResult.Payload) + r.deps.ToolResultOverhead
		total += sizes[i]
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(sizes[b], sizes[a]) })
	for _, index := range order {
		if total <= resultBudget {
			break
		}
		if sizes[index] <= r.deps.KeepToolResultTokens {
			continue
		}
		prior := results[index].ToolResult
		bounded, err := toolExecutor.SpillResult(prior)
		if err != nil {
			bounded = tools.NewToolError("tool_output_save_failed", "The operation already ran, but saving its output failed: "+err.Error()+". Do not rerun the operation to recover output.")
			bounded.SideEffect = prior.SideEffect
		}
		results[index].ToolResult = bounded
		total += appcontext.EstimateTokens(bounded.Payload) + r.deps.ToolResultOverhead - sizes[index]
	}
	return nil
}
