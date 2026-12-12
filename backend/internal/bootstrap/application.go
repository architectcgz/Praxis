// Package bootstrap 负责应用启动期的确定性依赖装配、首启初始化、失败逆序清理与资源收尾关闭。
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/core/naming"
	"praxis/internal/core/run"
	"praxis/internal/core/session"
	"praxis/internal/platform"
	"praxis/internal/provider/httpclient"
	"praxis/internal/storage/history"
	"praxis/internal/storage/sqlite"
	"praxis/internal/tools"
)

// Options 定义启动装配阶段由 SDK 注入的事件出口、受信内部 Hook 与后台任务父上下文。
type Options struct {
	Emitter func(core.Event)
	Hooks   []any
	Parent  context.Context
}

// Runtime 保存启动装配完成的只读共享运行时组件与底层资源，由 sdk.App 托管生命周期与退出排空。
type Runtime struct {
	Root        config.DataRoot
	Policy      config.Policy
	Config      *config.Config
	Database    *sqlite.Database
	History     *history.Store
	Naming      *naming.Service
	Coordinator *run.Coordinator
	Session     session.Dependencies
	Logger      *platform.Logger

	httpClient *httpclient.Client
	prevLogger *slog.Logger
}

// Assemble 按确定性依赖拓扑完成数据目录就绪、日志打开、工具注册、配置加载、元数据库初始化与打开、
// 历史存储、模型客户端以及 Naming/Hook/Coordinator 装配；任一步失败按逆序释放已开资源并返回结构化错误。
func Assemble(ctx context.Context, opts Options) (_ *Runtime, retErr error) {
	policy := config.DefaultPolicy()
	startupCtx, cancel := context.WithTimeout(ctx, policy.Lifecycle.StartupWait)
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
		retErr = classifyStartupError(retErr)
		if logger != nil {
			logger.Error("application assemble failed", "code", core.CodeOf(retErr), "error", retErr)
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), policy.Lifecycle.Shutdown)
		defer closeCancel()
		// 逆序释放已打开资源，避免启动失败残留 SQLite 文件锁或日志句柄；清理次错不覆盖主错误。
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanupErr := cleanups[i](closeCtx)
			if cleanupErr == nil {
				continue
			}
			if i == 0 {
				retErr = fmt.Errorf("%w (close logger failed: %v)", retErr, cleanupErr)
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

	root, err := config.ResolveDataRoot()
	if err != nil {
		return nil, err
	}
	if err := root.EnsureDirectories(); err != nil {
		return nil, err
	}

	logger, err = platform.OpenLogger(root.ApplicationLog, platform.LogOptions{
		MaxFileBytes:  policy.Logging.MaxFileBytes,
		MaxBackups:    policy.Logging.MaxBackups,
		MaxEntryBytes: policy.Logging.MaxEntryBytes,
	})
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

	spill := tools.NewOutputSpill(root.ToolOutput)
	registry, err := RegisterBuiltinTools(policy)
	if err != nil {
		return nil, err
	}

	cfg, err := LoadInitialConfig(startupCtx, root, registry)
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

	httpClient, modelClient := newModelClient(cfg, policy)
	cleanups = append(cleanups, func(context.Context) error {
		httpClient.CloseIdleConnections()
		return nil
	})

	emit := opts.Emitter
	if emit == nil {
		emit = func(core.Event) {}
	}
	namingSvc, coordinator, err := assembleCoordinator(
		opts,
		cfg,
		policy,
		registry,
		spill,
		db,
		modelClient,
		emit,
	)
	if err != nil {
		return nil, err
	}
	cleanups = append(cleanups, namingSvc.Shutdown)

	// OnDeregister 由 SDK 为每个 Session 按所属 Project 实例单独绑定。
	sessionDeps := session.Dependencies{
		History:             historyStore,
		PrimaryName:         cfg.Agents.Primary().Name,
		DefaultApprovalMode: cfg.Settings.ApprovalMode,
		Emitter:             emit,
	}

	if err := startupCtx.Err(); err != nil {
		return nil, err
	}

	logger.Info("application assemble completed")
	ready = true
	return &Runtime{
		Root:        root,
		Policy:      policy,
		Config:      cfg,
		Database:    db,
		History:     historyStore,
		Naming:      namingSvc,
		Coordinator: coordinator,
		Session:     sessionDeps,
		Logger:      logger,
		httpClient:  httpClient,
		prevLogger:  prevLogger,
	}, nil
}

// CloseResources 仅在 SDK 完成任务停运、会话关闭与空会话清理后调用，按序关闭连接池、数据库与日志。
func (r *Runtime) CloseResources(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if r.httpClient != nil {
		r.httpClient.CloseIdleConnections()
	}

	var errs []error
	if r.Database != nil {
		if err := r.Database.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if r.Logger != nil {
		if len(errs) > 0 {
			r.Logger.Error("application close resources encountered errors", "error", errors.Join(errs...))
		} else {
			r.Logger.Info("application close resources completed")
		}
		if r.prevLogger != nil {
			slog.SetDefault(r.prevLogger)
			r.prevLogger = nil
		}
		if err := r.Logger.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func classifyStartupError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, core.ErrRequestTimeout) {
		return core.NewError(
			core.ErrApplicationStartupFailed,
			map[string]any{core.ErrParamReason: "timeout"},
			err,
		)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, core.ErrRequestCanceled) {
		return core.NewError(
			core.ErrApplicationStartupFailed,
			map[string]any{core.ErrParamReason: "canceled"},
			err,
		)
	}
	if _, ok := errors.AsType[*core.Error](err); ok {
		return err
	}
	return core.NewError(core.ErrApplicationStartupFailed, nil, err)
}
