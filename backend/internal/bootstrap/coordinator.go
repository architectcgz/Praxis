package bootstrap

import (
	"context"
	"fmt"

	"praxis/internal/config"
	modelctx "praxis/internal/context"
	"praxis/internal/core/naming"
	"praxis/internal/core/run"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/modelcall"
	"praxis/internal/storage/sqlite"
	"praxis/internal/tools"
)

// assembleCoordinator 按单向拓扑组装 Naming、Hook 分发器、压缩器、审批门、工具批执行器与 Coordinator。
func assembleCoordinator(
	opts Options,
	cfg *config.Config,
	registry *tools.ToolRegistry,
	spill tools.OutputSpill,
	db *sqlite.Database,
	modelClient modelcall.Client,
) (*naming.Service, *run.Coordinator, error) {
	namingSvc := naming.New(naming.Dependencies{
		Parent:      opts.Parent,
		UpdateTitle: db.UpdateTitle,
		Model:       cfg.TitleModel,
		Complete:    modelClient.Complete,
		Emit:        opts.Emitter,
	})

	allHooks := make([]any, 0, 1+len(opts.Hooks))
	allHooks = append(allHooks, namingSvc)
	allHooks = append(allHooks, opts.Hooks...)
	hooks, err := hook.NewDispatcher(allHooks...)
	if err != nil {
		_ = namingSvc.Shutdown(context.Background())
		return nil, nil, fmt.Errorf("register hooks: %w", err)
	}

	compressor := modelctx.NewCompressor(hooks)
	approvalGate := approval.NewGate(opts.Emitter)
	executor := toolexecution.NewExecutor(toolexecution.Dependencies{
		Emitter: opts.Emitter,
		Hooks:   hooks,
		Spill:   spill,
	})
	coordinator := run.NewCoordinator(run.CoordinatorDependencies{
		Config:       cfg,
		Registry:     registry,
		ModelClient:  modelClient,
		Compressor:   compressor,
		Executor:     executor,
		ApprovalGate: approvalGate,
		Hooks:        hooks,
		Emitter:      opts.Emitter,
	})
	return namingSvc, coordinator, nil
}
