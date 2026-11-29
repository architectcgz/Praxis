package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"praxis/internal/config"
	"praxis/internal/engine/coordinator"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/loop"
	"praxis/internal/event"
	"praxis/internal/logging"
	configurationservice "praxis/internal/service/configuration"
	projectservice "praxis/internal/service/project"
	sessionservice "praxis/internal/service/session"
	"praxis/internal/storage"
	"praxis/internal/tools"
	"praxis/wails/bindings"
)

type storageResources struct {
	storage *storage.Store
	logger  *logging.Logger
}

func openStorage(ctx context.Context, root config.DataRoot, logOutput io.Writer, logLevel logging.Level) (storageResources, error) {
	logger, err := logging.Open(root.ApplicationLog, logOutput, logLevel)
	if err != nil {
		return storageResources{}, fmt.Errorf("open runtime log: %w", err)
	}
	logger.Infof("application open started root=%s", root.Root)
	state, err := storage.Open(ctx, root.Root, root.Projects)
	if err != nil {
		logger.Errorf("open storage failed: %v", err)
		_ = logger.Close()
		return storageResources{}, fmt.Errorf("open storage: %w", err)
	}
	return storageResources{
		storage: state,
		logger:  logger,
	}, nil
}

func buildSessions(store *storage.Store, core *coordinator.Coordinator, configurations *configurationservice.Service) *sessionservice.Service {
	return sessionservice.NewService(sessionservice.Dependencies{
		Core:     core,
		Config:   configurations,
		Projects: store.Projects,
		Sessions: store.Sessions,
	})
}

// Application 拥有进程资源；业务状态与执行生命周期分别由业务能力和 Coordinator 管理。
type Application struct {
	storageResources
	frontend      bindings.Services
	sessions      *sessionservice.Service
	coordinator   *coordinator.Coordinator
	configuration *configuration
}

func (a *Application) Services() bindings.Services {
	if a == nil {
		return bindings.Services{}
	}
	return a.frontend
}

// Options 在装配阶段注入运行期固定的依赖。
type Options struct {
	Runner       *loop.Runner
	Tools        []tools.Tool
	Hooks        []any
	OnAgentEvent func(event.Event)
	LogOutput    io.Writer
	LogLevel     logging.Level
}

// Open 只做高层装配；会话 Context 按需恢复，启动不继续旧 Run。
func Open(ctx context.Context, root config.DataRoot, runtime config.Runtime, options Options) (_ *Application, err error) {
	ctx, cancel := context.WithTimeout(ctx, runtime.Lifecycle.StartupWait)
	defer cancel()
	if err := root.Initialize(ctx); err != nil {
		return nil, err
	}
	if err := root.InitializeDefaultFiles(ctx); err != nil {
		return nil, err
	}
	resources, err := openStorage(ctx, root, options.LogOutput, options.LogLevel)
	if err != nil {
		return nil, err
	}
	a := &Application{storageResources: resources}
	ready := false
	defer func() {
		if ready {
			return
		}
		// 关闭日志前保存启动失败原因，不能只依赖桌面宿主的控制台输出。
		a.logger.Errorf("application open failed: %v", err)
		// 装配失败先关闭执行入口，再关闭存储与日志资源。
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runtime.Lifecycle.Shutdown)
		defer cancel()
		if a.coordinator != nil {
			_ = a.coordinator.Close(closeCtx)
		}
		if a.configuration != nil {
			a.configuration.closeIdleConnections()
		}
		_ = a.storage.Close(closeCtx)
		_ = a.logger.Close()
	}()
	registry, err := buildToolRegistry(runtime.Tools, options.Tools)
	if err != nil {
		return nil, err
	}
	a.configuration = newConfiguration(root, registry, runtime.Model, a.logger)
	emitter := event.NewEmitter(options.OnAgentEvent)
	hooks, err := hook.NewDispatcher(options.Hooks...)
	if err != nil {
		return nil, err
	}
	a.coordinator = buildCoordinator(resources, registry, hooks, emitter, options.Runner, root.ToolOutput, runtime)
	if err := registerSystemTools(registry, a.coordinator); err != nil {
		return nil, err
	}
	configurations := configurationservice.NewService(configurationservice.Dependencies{
		Load:    a.configuration.load,
		Gate:    a.coordinator,
		Emitter: emitter,
		Logger:  a.logger,
	})
	if err := configurations.Initialize(ctx); err != nil {
		return nil, err
	}
	a.sessions = buildSessions(a.storage, a.coordinator, configurations)
	projects := projectservice.NewService(projectservice.Dependencies{
		Projects:  a.storage.Projects,
		Directory: storage.LocalDirectory{},
	})
	a.frontend = bindings.Services{
		Projects:      projects,
		Sessions:      a.sessions,
		Configuration: configurations,
	}
	a.logger.Infof("application open completed ready=true")
	ready = true
	return a, nil
}

func (a *Application) ApplicationLogger() *logging.Logger {
	return a.logger
}

// Close 只有在全部执行退出后才关闭存储；超时保留资源供后续关闭重试。
func (a *Application) Close(ctx context.Context) error {
	logger := a.logger
	logger.Infof("application close started")
	if err := a.coordinator.Close(ctx); err != nil {
		logger.Errorf("execution close incomplete: %v", err)
		return err
	}
	sessionErr := a.sessions.CleanupEmptySessions(ctx)
	if err := ctx.Err(); err != nil {
		// 清理超时时保留可写存储，后续关闭仍能接纳尚未完成的会话删除。
		return errors.Join(sessionErr, err)
	}
	a.configuration.closeIdleConnections()
	storageErr := a.storage.Close(ctx)
	if sessionErr != nil || storageErr != nil {
		logger.Errorf("application close encountered errors sessions=%v storage=%v", sessionErr, storageErr)
	} else {
		logger.Infof("application close completed")
	}
	if ctx.Err() != nil {
		return errors.Join(sessionErr, storageErr)
	}
	return errors.Join(sessionErr, storageErr, logger.Close())
}
