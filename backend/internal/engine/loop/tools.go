package loop

import (
	"context"
	"errors"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/provider"
	"praxis/internal/tools"
	"slices"
	"sync"
	"sync/atomic"
)

func prepareToolCalls(params RunParams, turnID identity.TurnID, values []provider.ToolCall) []entry.ToolCall {
	calls := make([]entry.ToolCall, 0, len(values))
	for _, call := range values {
		calls = append(calls, entry.ToolCall{
			CallKey: tools.CallKey{
				RunID:  params.ID,
				CallID: call.ID,
			},
			SessionID: params.SessionID,
			AgentID:   params.AgentID,
			TurnID:    turnID,
			Name:      call.Name,
			Arguments: call.Arguments,
		})
	}
	return calls
}

// runToolCalls 用只读批次和修改屏障执行，完成顺序只影响通知，全部回执按声明顺序一次保存。
func (r *Runner) runToolCalls(ctx context.Context, params RunParams, deps RunDependencies, toolExecutor ToolExecutor, calls []entry.ToolCall, availableTools *runTools, loaded []tools.ToolName) error {
	if len(calls) == 0 {
		return nil
	}
	batchCtx, cancelBatch := context.WithCancel(ctx)
	defer cancelBatch()
	outcomes := make([]toolexecution.CallResult, len(calls))
	failures := make([]error, len(calls))
	completed := make([]bool, len(calls))
	var executionErr error
	deps.ExecuteTools(deps.AppendEntry, func(submitEntry entry.AppendEntry) {
		execute := func(index int) {
			call := calls[index]
			if tool, ok := availableTools.resolve(call.Name, loaded); ok {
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
			r.emit(params, call.TurnID, event.ToolResult{
				CallID:  call.CallID,
				Result:  result.Payload,
				IsError: result.ErrorClass != "",
				Timing:  outcomes[index].Timing,
			})
		}
		for index := 0; index < len(calls); {
			if err := ctx.Err(); err != nil {
				executionErr = err
				break
			}
			end := index + 1
			if availableTools.isReadOnly(calls[index].Name, loaded) {
				for end < len(calls) && availableTools.isReadOnly(calls[end].Name, loaded) {
					end++
				}
				var group sync.WaitGroup
				var next atomic.Int64
				for range min(end-index, r.ReadOnlyParallelism) {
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
	if err := r.boundToolResults(ctx, params, deps, toolExecutor, availableTools, outcomes); err != nil {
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
		RunID:      params.ID,
		TurnID:     calls[0].TurnID,
		AuthorKind: entry.AuthorTool,
		Payload: entry.Message{
			Role:    entry.RoleTool,
			Content: content,
		},
	}
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	stored, inserted, err := deps.AppendEntry(commitCtx, value)
	if err != nil {
		return errorcode.ErrStorage.Wrap(errors.Join(executionErr, err))
	}
	r.emit(params, calls[0].TurnID, event.EntriesAppended{Entries: []*entry.Entry{stored}})
	if inserted {
		for index, result := range outcomes {
			if result.OperationID == "" {
				continue
			}
			identity := runIdentity(params, calls[index].TurnID)
			identity.OperationID = result.OperationID
			if err := r.HookDispatcher.AfterToolExecution(commitCtx, hook.ToolExecutionResult{
				ToolExecution: hook.ToolExecution{
					Identity:  identity,
					Call:      calls[index],
					Arguments: string(result.Arguments),
				},
				Result: result.ToolResult,
				Err:    result.Err,
			}); err != nil {
				r.Logf("after tool execution hook failed: %v", err)
			}
		}
	}
	return executionErr
}

// boundToolResults 在正式回执创建前共享整组预算，优先转存最大的结果，不截断结构化内容。
func (r *Runner) boundToolResults(ctx context.Context, params RunParams, deps RunDependencies, toolExecutor ToolExecutor, availableTools *runTools, results []toolexecution.CallResult) error {
	if params.Model.ContextWindow <= 0 {
		return nil
	}
	readCtx, cancel := r.commitContext(ctx)
	defer cancel()
	entries, err := deps.ReadEntries(readCtx)
	if err != nil {
		return errorcode.ErrStorage.Wrap(err)
	}
	modelContext := appcontext.ModelContextFromEntries(params.SystemPrompt, entries)
	nextLoaded := modelContext.LoadedTools()
	for _, result := range results {
		if result.ToolResult.ErrorClass == "" {
			nextLoaded = append(nextLoaded, result.ToolResult.LoadedTools...)
		}
	}
	request := provider.Request{
		Context:         modelContext,
		Model:           params.Model,
		Tools:           availableTools.immediate,
		DeferredTools:   availableTools.deferred,
		LoadedTools:     availableTools.loadedTools(nextLoaded),
		MaxOutputTokens: params.Model.MaxOutputTokens,
	}
	input, err := r.ModelCaller.EstimateRequestTokens(request, deps.Budget)
	if err != nil {
		return err
	}
	margin := r.CompressionPolicy.Margin(params.Model.ContextWindow)
	budget := max(0, params.Model.ContextWindow-params.Model.MaxOutputTokens-margin-input)
	sizes := make([]int, len(results))
	order := make([]int, len(results))
	total := 0
	for i, result := range results {
		sizes[i] = appcontext.EstimateTokens(result.ToolResult.Payload) + r.ToolResultOverhead
		total += sizes[i]
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return sizes[b] - sizes[a] })
	for _, index := range order {
		if total <= budget {
			break
		}
		if sizes[index] <= r.KeepToolResultTokens {
			continue
		}
		prior := results[index].ToolResult
		bounded, err := toolExecutor.SpillResult(prior)
		if err != nil {
			bounded = tools.NewToolError("tool_output_save_failed", "The operation already ran, but saving its output failed: "+err.Error()+". Do not rerun the operation to recover output.")
			bounded.SideEffect = prior.SideEffect
		}
		results[index].ToolResult = bounded
		total -= sizes[index]
		sizes[index] = appcontext.EstimateTokens(bounded.Payload) + r.ToolResultOverhead
		total += sizes[index]
	}
	return nil
}
