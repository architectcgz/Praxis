package run

import (
	"context"
	"errors"
	"fmt"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/modelcall"
	"praxis/internal/entry"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/provider"
	"praxis/internal/timing"
	"slices"
	"strings"
)

// buildContext 只选择本轮所需的 Entry 引用；Hook 只读观察，容量评估在构建完成后执行。
func (r *Run) buildContext(ctx context.Context, entries []*entry.Entry) appcontext.ModelContext {
	built := appcontext.ModelContextFromEntries(r.definition.Instructions, entries)
	hookIdentity := runIdentity(r, "")
	hookIdentity.OperationID = identity.NewOperationID()
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	if hookErr := r.deps.HookDispatcher.AfterContextBuild(commitCtx, hook.ContextBuilt{
		Identity: hookIdentity,
		Context:  built,
	}); hookErr != nil {
		r.deps.Logger.Errorf("after context build hook failed run_id=%s: %v", r.id, hookErr)
	}
	return built
}

// compress 在上下文构建完成后评估容量，摘要写入成功后才用于模型请求。
func (r *Run) compress(ctx context.Context, budget *appcontext.Budget, request provider.Request) (compressed appcontext.ModelContext, err error) {
	value := request.Context
	reservedTokens, err := modelcall.EstimateOverhead(provider.ActiveTools(request), nil)
	if err != nil {
		return value, errorcode.ErrContract.Wrap(err)
	}
	compression := hook.ContextCompression{
		Identity: runIdentity(r, ""),
		Context:  value,
	}
	compression.OperationID = identity.NewOperationID()
	if hookErr := r.deps.HookDispatcher.BeforeContextCompression(ctx, compression); hookErr != nil {
		return value, errorcode.ErrInternal.Wrap(hookErr)
	}
	compressed, changed := value, false
	defer func() {
		commitCtx, cancel := r.commitContext(ctx)
		defer cancel()
		if hookErr := r.deps.HookDispatcher.AfterContextCompression(commitCtx, hook.ContextCompressionResult{
			ContextCompression: compression,
			ContextAfter:       compressed,
			Changed:            changed,
			Err:                err,
		}); hookErr != nil {
			r.deps.Logger.Errorf("after context compression hook failed: %v", hookErr)
		}
	}()
	inputTokens, err := r.deps.ModelCaller.EstimateRequestTokens(request, budget)
	if err != nil {
		return value, errorcode.ErrContract.Wrap(err)
	}
	span := timing.NewSpan()
	span.Start()
	var requests []identity.ModelRequestID
	policy := r.deps.CompressionPolicy
	generated, needed, err := appcontext.Compress(ctx, value, r.input, appcontext.CompressOptions{
		InputTokens:     inputTokens,
		ContextWindow:   r.model.ContextWindow,
		MaxOutputTokens: r.model.MaxOutputTokens,
		ReservedTokens:  reservedTokens + policy.Margin(r.model.ContextWindow) + policy.RequestReserveTokens,
	}, policy, func(summaryCtx context.Context, summaryInput appcontext.ModelContext, limit int) (string, error) {
		text, requestID, err := r.summarizeContext(summaryCtx, summaryInput, limit)
		if requestID != "" {
			requests = append(requests, requestID)
		}
		return text, err
	})
	measured := span.End()
	if err != nil {
		return value, modelcall.WrapModelError(err)
	}
	if !needed {
		return value, nil
	}
	summaryEntry := generated.Entries[0]
	summary := summaryEntry.Payload.(entry.Summary)
	summary.Timing = measured
	summary.RequestIDs = requests
	summaryEntry.Payload = summary
	summaryEntry.ID = identity.NewEntryID()
	commitCtx, cancel := r.commitContext(ctx)
	defer cancel()
	accepted, _, err := r.AppendEntry(commitCtx, *summaryEntry)
	if err != nil {
		return value, storageFailure(err)
	}
	compressed, changed = generated, true
	compressed.Entries[0] = accepted
	r.deps.Emitter.Emit(event.Event{
		Source:  r.EventSource(""),
		Payload: event.EntriesAppended{Entries: []*entry.Entry{accepted}},
	})

	r.deps.Logger.Infof("context compressed run_id=%s entriesBefore=%d entriesAfter=%d", r.id, len(value.Entries), len(compressed.Entries))
	return compressed, nil
}

func (r *Run) remindContextBudget(request provider.Request, budget *appcontext.Budget) (provider.Request, error) {
	policy := r.deps.CompressionPolicy
	tokens, err := r.deps.ModelCaller.EstimateRequestTokens(request, budget)
	if err != nil {
		return request, err
	}
	if appcontext.NearContextLimit(tokens, request.MaxOutputTokens, request.Model.ContextWindow, policy.NearLimitPercent) {
		hint := &entry.Entry{
			Payload: entry.Message{
				Role: entry.RoleUser,
				Content: []entry.ContentBlock{
					entry.TextBlock{Text: fmt.Sprintf("[本次请求的运行提示] 估算输入 %d tokens，输出预留 %d tokens，窗口 %d tokens。请优先完成当前任务，并按需分段读取工具输出。", tokens, request.MaxOutputTokens, request.Model.ContextWindow)},
				},
			},
		}
		request.Context.Entries = append(slices.Clone(request.Context.Entries), hint)
		tokens, err = r.deps.ModelCaller.EstimateRequestTokens(request, budget)
		if err != nil {
			return request, err
		}
	}
	return request, policy.CheckCapacity(tokens, request.MaxOutputTokens, request.Model.ContextWindow)
}

// summarizeContext 在 Turn 之间生成归属于 Run 的摘要，不执行工具或发布回答文本。
func (r *Run) summarizeContext(ctx context.Context, input appcontext.ModelContext, limit int) (string, identity.ModelRequestID, error) {
	request := provider.Request{
		RunID:           r.id,
		PromptCacheKey:  r.sessionID.String(),
		Context:         input,
		Model:           r.model,
		MaxOutputTokens: limit,
	}
	requestCtx, cancel := context.WithTimeout(ctx, r.deps.SummaryTimeout)
	defer cancel()
	response, err := r.request(requestCtx, nil, request, entry.ModelRequestSummary)
	if err != nil {
		return "", response.RequestID, err
	}
	if len(response.ToolCalls()) != 0 {
		return "", response.RequestID, errors.New("context summary returned a tool call")
	}
	return strings.TrimSpace(response.Text()), response.RequestID, nil
}
