package run

import (
	"context"
	"fmt"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/core/session"
	"praxis/internal/modelcall"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

// loop 封装单 Agent 多轮 ReAct 迭代；组件只读共享，事件回调按次传入，预算锚点与消息序列只属于一次 execute。
type loop struct {
	emit       func(core.Event)
	compressor *modelctx.Compressor
	executor   *toolexecution.Executor
}

type loopParams struct {
	source          core.EventSource
	sess            *session.Session
	agent           *session.Agent
	model           core.ModelConfig
	tools           *tools.ToolSet
	authorizer      toolexecution.Authorizer
	streamIteration func(context.Context, string, provider.Request, func(modelcall.Delta)) (modelcall.Response, error)
	completeSummary func(context.Context, string, provider.Request) (modelcall.Response, error)
}

type turnResult struct {
	status           core.TurnStatus
	assistantMessage *core.Message
	stats            core.RunStats
	hasToolCalls     bool
}

func (l loop) execute(
	ctx context.Context,
	value modelctx.ModelContext,
	p loopParams,
	recordTurn func(turnResult),
) error {
	budget := modelctx.NewBudget()
	for range maxTurns {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 只在本轮的值副本上补齐 TurnID，运行级事件不携带轮次。
		t := turn{params: p}
		t.params.source.TurnID = platform.NewTurnID()
		l.emit(core.Event{Source: t.params.source, Payload: core.TurnStarted{}})
		err := l.executeTurn(ctx, &t, &value, budget)
		switch {
		case err == nil:
			t.result.status = core.TurnStatusCompleted
			t.result.stats.Turns = 1
		case interrupted(ctx, err):
			t.result.status = core.TurnStatusInterrupted
		default:
			t.result.status = core.TurnStatusFailed
		}
		// 一旦开始，无论有无可用答复，都必须交接已发生的请求和工具开销。
		l.emit(core.Event{Source: t.params.source, Payload: core.TurnEnded{Status: t.result.status}})
		recordTurn(t.result)
		if err != nil {
			return err
		}
		if !t.result.hasToolCalls {
			return nil
		}
	}
	return core.NewError(
		core.ErrExecutionResourceLimit,
		nil,
		fmt.Errorf("run exceeded max turns (%d)", maxTurns),
	)
}
