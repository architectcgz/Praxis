// Package bootstrap 负责应用启动期的确定性依赖装配、首启初始化、失败逆序清理与资源收尾关闭。
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/core/run"
	"praxis/internal/core/session"
	"praxis/internal/mcp"
	"praxis/internal/memory"
	"praxis/internal/modelcall"
	"praxis/internal/platform"
	"praxis/internal/proactive"
	"praxis/internal/provider/httpclient"
	"praxis/internal/storage/history"
	"praxis/internal/storage/sqlite"
	"praxis/internal/tools"
)

const (
	startupWaitTimeout = 30 * time.Second
	cleanupTimeout     = 30 * time.Second
)

// Options 定义启动装配阶段由守护层注入的目录覆盖、事件出口、系统提示词构造器与主动触达回调。
type Options struct {
	DataDir           string
	LogToStderr       bool
	Emitter           func(core.Event)
	BuildSystemPrompt func(workDir string) string
	RunScheduled      func(ctx context.Context, job proactive.Schedule) error
	RunHeartbeat      func(ctx context.Context) (bool, error)
}

// Runtime 保存启动装配完成的只读共享运行时组件与底层资源，由 daemon.Service 托管生命周期与退出排空。
type Runtime struct {
	Root        config.DataRoot
	Config      *config.Config
	Database    *sqlite.Database
	Memory      *memory.Store
	Proactive   *proactive.Engine
	Coordinator *run.Coordinator
	ModelClient modelcall.Client
	HTTPClient  *http.Client
	Session     session.Dependencies

	logger        *platform.Logger
	rawHTTPClient *httpclient.Client
	mcpManager    *mcp.Manager
	prevLogger    *slog.Logger
}

// Assemble 按确定性依赖拓扑完成数据目录就绪、日志、配置、数据库、历史、记忆、主动引擎、工具与 Coordinator 装配；
// 任一步失败按逆序释放已开资源并返回结构化错误。
func Assemble(ctx context.Context, opts Options) (_ *Runtime, retErr error) {
	startupCtx, cancel := context.WithTimeout(ctx, startupWaitTimeout)
	defer cancel()

	var (
		logger   *platform.Logger
		cleanups []func(context.Context) error
		ready    bool
	)
	defer func() {
		if ready {
			return
		}
		retErr = mapStartupContextError(retErr)
		if retErr != nil && logger != nil {
			logger.Error("application assemble failed", "code", core.CodeOf(retErr), "error", retErr)
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer closeCancel()
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanupErr := cleanups[i](closeCtx)
			if cleanupErr == nil {
				continue
			}
			if i == 0 {
				if retErr != nil {
					retErr = fmt.Errorf("%w (close logger failed: %v)", retErr, cleanupErr)
				} else {
					retErr = cleanupErr
				}
				continue
			}
			if logger != nil {
				logger.Warn("cleanup resource after assemble failure failed", "error", cleanupErr)
			}
		}
	}()

	if err := startupCtx.Err(); err != nil {
		return nil, err
	}

	root, err := config.ResolveDataRoot(opts.DataDir)
	if err != nil {
		return nil, err
	}
	if err := root.EnsureDirectories(); err != nil {
		return nil, err
	}

	logger, err = platform.OpenLogger(root.ApplicationLog, opts.LogToStderr)
	if err != nil {
		return nil, err
	}
	prevLogger := slog.Default()
	slog.SetDefault(logger.Slog())
	cleanups = append(cleanups, func(context.Context) error {
		slog.SetDefault(prevLogger)
		return logger.Close()
	})
	logger.Info("application assemble started", "root", root.Root)

	cfg, err := loadInitialConfig(startupCtx, root)
	if err != nil {
		return nil, err
	}

	if err := sqlite.Initialize(startupCtx, root.Root); err != nil {
		return nil, err
	}
	db, err := sqlite.Open(startupCtx, root.Root)
	if err != nil {
		return nil, err
	}
	cleanups = append(cleanups, db.Close)

	historyStore := history.New(root.Root)

	memStore := memory.NewStore(root.MemoryDir)
	if err := memStore.EnsureInitialized(); err != nil {
		return nil, err
	}

	rawHTTP, modelClient := newModelClient(cfg.Settings.Proxy, cfg.Credentials)
	cleanups = append(cleanups, func(context.Context) error {
		rawHTTP.CloseIdleConnections()
		return nil
	})

	proactiveEngine := proactive.NewEngine(proactive.Dependencies{
		Store:        db,
		Config:       cfg.Settings.Proactive,
		RunScheduled: opts.RunScheduled,
		RunHeartbeat: opts.RunHeartbeat,
	})

	spill := tools.NewOutputSpill(root.ToolOutput)
	registry := registerBuiltinTools(rawHTTP.Standard(), memStore, proactiveEngine)

	mcpManager, err := mcp.Open(startupCtx, cfg.MCP, cfg.Settings.Proxy, registry.ReplaceSource)
	if err != nil {
		return nil, err
	}
	cleanups = append(cleanups, mcpManager.Close)

	coordinator := assembleCoordinator(
		cfg.Catalog,
		cfg.Agents,
		registry,
		spill,
		modelClient,
		opts.Emitter,
		opts.BuildSystemPrompt,
	)

	sessionDeps := session.Dependencies{
		History:             historyStore,
		PrimaryName:         cfg.Agents.Primary().Name,
		DefaultApprovalMode: cfg.Settings.ApprovalMode,
		Emitter:             opts.Emitter,
	}

	if err := startupCtx.Err(); err != nil {
		return nil, err
	}

	logger.Info("application assemble completed")
	ready = true
	return &Runtime{
		Root:          root,
		Config:        cfg,
		Database:      db,
		Memory:        memStore,
		Proactive:     proactiveEngine,
		Coordinator:   coordinator,
		ModelClient:   modelClient,
		HTTPClient:    rawHTTP.Standard(),
		Session:       sessionDeps,
		logger:        logger,
		rawHTTPClient: rawHTTP,
		mcpManager:    mcpManager,
		prevLogger:    prevLogger,
	}, nil
}

// CloseResources 在守护层完成任务停运与会话关闭后调用，按序关闭 MCP 会话、连接池、数据库与日志。
func (r *Runtime) CloseResources(ctx context.Context) error {
	var errs []error
	if err := r.mcpManager.Close(ctx); err != nil {
		errs = append(errs, err)
	}
	r.rawHTTPClient.CloseIdleConnections()

	if err := r.Database.Close(ctx); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		r.logger.Error("application close resources encountered errors", "error", errors.Join(errs...))
	} else {
		r.logger.Info("application close resources completed")
	}
	slog.SetDefault(r.prevLogger)
	if err := r.logger.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func mapStartupContextError(err error) error {
	if err == nil || core.CodeOf(err) != "" {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(
			core.ErrApplicationStartupFailed,
			map[string]any{core.ErrParamReason: "timeout"},
			err,
		)
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(
			core.ErrApplicationStartupFailed,
			map[string]any{core.ErrParamReason: "canceled"},
			err,
		)
	}
	return err
}
