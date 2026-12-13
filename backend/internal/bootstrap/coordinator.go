package bootstrap

import (
	"context"
	"fmt"
	"slices"

	"praxis/core"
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

// defaultMaxTurns 限制单次 Run 的最大 ReAct 迭代轮数，防止异常模型陷入无限工具循环。
const defaultMaxTurns = 100

// assembleCoordinator 按单向拓扑组装 Naming、Hook 分发器、压缩器、审批门、工具批执行器、Loop 与 Coordinator。
func assembleCoordinator(
	opts Options,
	cfg *config.Config,
	policy config.Policy,
	registry *tools.ToolRegistry,
	spill tools.OutputSpill,
	db *sqlite.Database,
	modelClient modelcall.Client,
	emit func(core.Event),
) (*naming.Service, *run.Coordinator, error) {
	parent := opts.Parent
	if parent == nil {
		parent = context.Background()
	}

	namingSvc := naming.New(naming.Dependencies{
		Parent:   parent,
		Database: db,
		Model:    cfg.TitleModel,
		Client:   modelClient,
		Emit:     emit,
		Timeout:  policy.Review.Timeout,
	})

	allHooks := make([]any, 0, 1+len(opts.Hooks))
	allHooks = append(allHooks, namingSvc)
	allHooks = append(allHooks, opts.Hooks...)
	hooks, err := hook.NewDispatcher(allHooks...)
	if err != nil {
		_ = namingSvc.Shutdown(context.Background())
		return nil, nil, fmt.Errorf("register hooks: %w", err)
	}

	budgetPolicy := modelctx.BudgetPolicy{
		MinMarginTokens:      policy.Context.MinMarginTokens,
		MarginPercent:        policy.Context.MarginPercent,
		RequestReserveTokens: policy.Context.RequestReserveTokens,
		NearLimitPercent:     policy.Context.NearLimitPercent,
	}
	compressor := modelctx.NewCompressor(
		modelctx.CompressionPolicy{
			BudgetPolicy:       budgetPolicy,
			TargetUsagePercent: policy.Context.TargetUsagePercent,
			MaxSummaryTokens:   policy.Context.MaxSummaryTokens,
		},
		hooks,
	)
	approvalGate := approval.NewGate(approval.Dependencies{
		Emitter: emit,
		ReviewPolicy: approval.ReviewPolicy{
			Timeout:           policy.Review.Timeout,
			MaxTextBytes:      policy.Review.MaxTextBytes,
			TargetReasonChars: policy.Review.TargetReasonChars,
			MaxReasonBytes:    policy.Review.MaxReasonBytes,
		},
	})
	executor := toolexecution.NewExecutor(toolexecution.Dependencies{
		Emitter:                emit,
		Hooks:                  hooks,
		Spill:                  spill,
		InlineResultBytes:      policy.Tools.InlineResultBytes,
		MaxReadOnlyConcurrency: policy.Execution.ReadOnlyParallelism,
	})
	loop := &run.Loop{
		Emitter:        emit,
		BudgetPolicy:   budgetPolicy,
		Compressor:     compressor,
		Executor:       executor,
		MaxTurns:       defaultMaxTurns,
		CommitTimeout:  policy.Lifecycle.Commit,
		SummaryTimeout: policy.Context.SummaryTimeout,
	}
	retryPolicy := modelcall.RetryPolicy{
		MaxAttempts:    policy.Model.MaxAttempts,
		RequestTimeout: policy.Model.RequestTimeout,
		Backoffs:       slices.Clone(policy.Model.RetryBackoffs),
	}
	coordinator := run.NewCoordinator(run.CoordinatorDependencies{
		Config:          cfg,
		Registry:        registry,
		ModelClient:     modelClient,
		RetryPolicy:     retryPolicy,
		Loop:            loop,
		ApprovalGate:    approvalGate,
		Hooks:           hooks,
		Emitter:         emit,
		CommitTimeout:   policy.Lifecycle.Commit,
		ActiveSubagents: policy.Execution.ActiveSubagents,
	})
	return namingSvc, coordinator, nil
}
