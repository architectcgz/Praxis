package bootstrap

import (
	"fmt"

	"praxis/internal/config"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/modelcall"
	"praxis/internal/tools"
)

// assembleCoordinator 按单向拓扑组装 Hook 分发器、压缩器、审批门、工具批执行器与 Coordinator。
func assembleCoordinator(
	opts Options,
	cfg *config.Config,
	registry *tools.ToolRegistry,
	spill tools.OutputSpill,
	modelClient modelcall.Client,
) (*run.Coordinator, error) {
	hooks, err := hook.NewDispatcher(opts.Hooks...)
	if err != nil {
		return nil, fmt.Errorf("register hooks: %w", err)
	}

	compressor := modelctx.NewCompressor(hooks)
	approvalGate := approval.NewGate(opts.Emitter)
	executor := toolexecution.NewExecutor(toolexecution.Dependencies{
		Emitter: opts.Emitter,
		Hooks:   hooks,
		Spill:   spill,
	})
	coordinator := run.NewCoordinator(run.CoordinatorDependencies{
		Config:            cfg,
		Registry:          registry,
		ModelClient:       modelClient,
		Compressor:        compressor,
		Executor:          executor,
		ApprovalGate:      approvalGate,
		Hooks:             hooks,
		Emitter:           opts.Emitter,
		BuildSystemPrompt: opts.BuildSystemPrompt,
	})
	return coordinator, nil
}
