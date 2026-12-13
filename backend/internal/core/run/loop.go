package run

import (
	"context"
	"time"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/core/session"
	"praxis/internal/modelcall"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

// Loop 的组件可跨会话共享；预算锚点与当前消息序列只属于一次 Execute。
type Loop struct {
	Emitter        func(core.Event)
	BudgetPolicy   modelctx.BudgetPolicy
	Compressor     *modelctx.Compressor
	Executor       *toolexecution.Executor
	MaxTurns       int
	CommitTimeout  time.Duration
	SummaryTimeout time.Duration
}

type LoopParams struct {
	Source          core.EventSource
	Session         *session.Session
	Agent           *session.Agent
	Model           core.ModelConfig
	Tools           *tools.ToolSet
	Authorizer      toolexecution.Authorizer
	StreamIteration func(context.Context, string, provider.Request, func(modelcall.Delta)) (modelcall.Response, error)
	CompleteSummary func(context.Context, string, provider.Request) (modelcall.Response, error)
}

type TurnResult struct {
	TurnID           string
	Status           core.TurnStatus
	AssistantMessage *core.Message
	ToolMessage      *core.Message
	Stats            core.RunStats
	HasToolCalls     bool
}

type LoopCallback interface {
	OnTurnEnded(context.Context, TurnResult) error
}

func (l *Loop) Execute(ctx context.Context, value modelctx.ModelContext, p LoopParams, cb LoopCallback) error {
	budget := modelctx.NewBudget(l.BudgetPolicy)
	for range l.MaxTurns {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 只在本轮的值副本上补齐 TurnID，运行级事件不携带轮次。
		t := turn{params: p}
		t.params.Source.TurnID = platform.NewTurnID()
		t.result.TurnID = t.params.Source.TurnID
		l.Emitter(core.Event{Source: t.params.Source, Payload: core.TurnStarted{}})
		err := l.executeTurn(ctx, &t, &value, budget)
		switch {
		case err == nil:
			t.result.Status = core.TurnStatusCompleted
			t.result.Stats.Turns = 1
		case interrupted(ctx, err):
			t.result.Status = core.TurnStatusInterrupted
		default:
			t.result.Status = core.TurnStatusFailed
		}
		// 一旦开始，无论有无可用答复，都必须交接已发生的请求和工具开销。
		l.Emitter(core.Event{Source: t.params.Source, Payload: core.TurnEnded{Status: t.result.Status}})
		callbackErr := cb.OnTurnEnded(ctx, t.result)
		if err != nil {
			return err
		}
		if callbackErr != nil || !t.result.HasToolCalls {
			return callbackErr
		}
	}
	return core.NewError(core.ErrExecutionResourceLimit, nil, nil)
}
