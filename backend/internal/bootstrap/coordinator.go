package bootstrap

import (
	"praxis/internal/config"
	appcontext "praxis/internal/context"
	"praxis/internal/engine/approval"
	"praxis/internal/engine/coordinator"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/modelcall"
	"praxis/internal/engine/run"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/event"
	"praxis/internal/tools"
)

func buildCoordinator(resources storageResources, systemTools coordinator.SystemToolProvider, hooks *hook.Dispatcher, emitter *event.Emitter, toolOutputDir string, runtime config.Runtime) *coordinator.Coordinator {
	budgetPolicy := appcontext.BudgetPolicy{
		MinMarginTokens:      runtime.Context.MinMarginTokens,
		MarginPercent:        runtime.Context.MarginPercent,
		RequestReserveTokens: runtime.Context.RequestReserveTokens,
	}
	modelCaller := modelcall.NewCaller(modelcall.Dependencies{
		HookDispatcher: hooks,
		Emitter:        emitter,
		Logf:           resources.logger.Infof,
		MaxAttempts:    runtime.Model.MaxAttempts,
		RequestTimeout: runtime.Model.RequestTimeout,
		CommitTimeout:  runtime.Lifecycle.Commit,
		BudgetPolicy:   budgetPolicy,
	})
	approvals := approval.NewGate(approval.GateDependencies{
		ModelCaller:    modelCaller,
		HookDispatcher: hooks,
		Emitter:        emitter,
		Logf:           resources.logger.Errorf,
		CommitTimeout:  runtime.Lifecycle.Commit,
		ReviewPolicy: approval.ReviewPolicy{
			Timeout:           runtime.Review.Timeout,
			MaxTextBytes:      runtime.Review.MaxTextBytes,
			TargetReasonChars: runtime.Review.TargetReasonChars,
			MaxReasonBytes:    runtime.Review.MaxReasonBytes,
		},
	})
	executor := toolexecution.NewExecutor(toolexecution.ExecutorDependencies{
		HookDispatcher:    hooks,
		Emitter:           emitter,
		Outputs:           tools.OutputFiles{Root: toolOutputDir},
		InlineResultBytes: runtime.Tools.InlineResultBytes,
	})

	runDeps := run.Dependencies{
		HookDispatcher: hooks,
		Logger:         resources.logger,
		Emitter:        emitter,
		ModelCaller:    modelCaller,
		PrepareTimeout: runtime.Lifecycle.Preparation,
		CommitTimeout:  runtime.Lifecycle.Commit,
		SettleTimeout:  runtime.Lifecycle.Settlement,
		SummaryTimeout: runtime.Context.SummaryTimeout,
		CompressionPolicy: appcontext.CompressionPolicy{
			BudgetPolicy:         budgetPolicy,
			NearLimitPercent:     runtime.Context.NearLimitPercent,
			SummaryTargetPercent: runtime.Context.SummaryTargetPercent,
			MaxSummaryTokens:     runtime.Context.MaxSummaryTokens,
		},
		ToolResultOverhead:   runtime.Context.ToolResultOverhead,
		KeepToolResultTokens: runtime.Context.KeepToolResultTokens,
		ReadOnlyParallelism:  runtime.Execution.ReadOnlyParallelism,
	}
	return coordinator.NewCoordinator(coordinator.Config{
		Emitter:           emitter,
		RunDependencies:   runDeps,
		HookDispatcher:    hooks,
		Logger:            resources.logger,
		Tools:             executor,
		SystemTools:       systemTools,
		Approvals:         approvals,
		SessionRecords:    resources.storage.Sessions,
		SessionLoader:     resources.storage.Sessions,
		Projects:          resources.storage.Projects,
		TransitionTimeout: runtime.Lifecycle.Transition,
		ShutdownTimeout:   runtime.Lifecycle.Shutdown,
		ActiveSubagents:   runtime.Execution.ActiveSubagents,
	})
}
