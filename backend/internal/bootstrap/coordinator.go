package bootstrap

import (
	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/modelcall"
	"praxis/internal/tools"
)

// assembleCoordinator 按单向拓扑组装强类型 Hook 分发器、压缩器、审批门、工具批执行器与 Coordinator。
func assembleCoordinator(
	catalog *core.ModelCatalog,
	agents core.AgentDefinitions,
	registry *tools.ToolRegistry,
	spill tools.OutputSpill,
	modelClient modelcall.Client,
	emitter func(core.Event),
	buildSystemPrompt func(workDir string) string,
) *run.Coordinator {
	compressionHooks := hook.NewCompressionDispatcher(hook.CompressionHooks{})
	toolHooks := hook.NewToolDispatcher(hook.ToolHooks{})
	runHooks := hook.NewRunDispatcher(hook.RunHooks{})

	compressor := modelctx.NewCompressor(compressionHooks)
	approvalGate := approval.NewGate(emitter)
	executor := toolexecution.NewExecutor(toolexecution.Dependencies{
		Emitter: emitter,
		Hooks:   toolHooks,
		Spill:   spill,
	})
	return run.NewCoordinator(run.CoordinatorDependencies{
		Catalog:           catalog,
		Agents:            agents,
		Registry:          registry,
		ModelClient:       modelClient,
		Compressor:        compressor,
		Executor:          executor,
		ApprovalGate:      approvalGate,
		Hooks:             runHooks,
		Emitter:           emitter,
		BuildSystemPrompt: buildSystemPrompt,
	})
}
