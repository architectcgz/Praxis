// Package sdk 提供不依赖桌面框架的项目、会话与运行入口。
package sdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/bootstrap"
	"praxis/internal/core/project"
)

const shutdownTimeout = 30 * time.Second

type Options struct{ Hooks []any }

// App 的锁只保护登记和准入，项目和会话自身的状态通过各自的短锁管理。
type App struct {
	rt              *bootstrap.Runtime
	ctx             context.Context
	cancel          context.CancelFunc
	events          subscriptions
	mu              sync.Mutex
	projects        map[string]*project.Project
	access          map[string]*projectAccess
	createdSessions map[string]string
	closing         bool
	active          int
	drained         chan struct{}
	closed          chan struct{}
	closeErr        error
}

func Open(ctx context.Context, opts Options) (*App, error) {
	parent, cancel := context.WithCancel(context.Background())
	a := &App{
		ctx:             parent,
		cancel:          cancel,
		projects:        make(map[string]*project.Project),
		access:          make(map[string]*projectAccess),
		createdSessions: make(map[string]string),
		drained:         make(chan struct{}),
		closed:          make(chan struct{}),
	}
	rt, err := bootstrap.Assemble(ctx, bootstrap.Options{
		Emitter: a.events.emit,
		Hooks:   opts.Hooks,
		Parent:  parent,
	})
	if err != nil {
		cancel()
		return nil, err
	}
	a.rt = rt
	return a, nil
}

func (a *App) enter(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return requestError(err)
	}
	if a.closing {
		return conflict("application_closing")
	}
	a.active++
	return nil
}

func (a *App) leave() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.active--
	if a.closing && a.active == 0 {
		close(a.drained)
	}
}

// launch 只能由尚未归还准入的调用方使用；登记到启动之间即使开始退出，也不会漏等执行者。
func (a *App) launch(work func(context.Context)) {
	a.mu.Lock()
	a.active++
	a.mu.Unlock()
	go func() { defer a.leave(); work(a.ctx) }()
}

// Close 在同一预算内关门并等待终态；超时绝不抢关仍被后台任务使用的资源。
func (a *App) Close(ctx context.Context) error {
	a.mu.Lock()
	if !a.closing {
		a.closing = true
		if a.active == 0 {
			close(a.drained)
		}
		a.mu.Unlock()
		budget, cancel := context.WithTimeout(ctx, shutdownTimeout)
		defer cancel()
		a.closeErr = a.shutdown(budget)
		close(a.closed)
		return a.closeErr
	}
	a.mu.Unlock()
	select {
	case <-a.closed:
		return a.closeErr
	case <-ctx.Done():
		return requestError(ctx.Err())
	}
}

func (a *App) shutdown(ctx context.Context) error {
	if err := a.rt.Coordinator.Shutdown(ctx); err != nil {
		return shutdownError("runs", err, nil)
	}
	select {
	case <-a.drained:
	case <-ctx.Done():
		return shutdownError("requests", ctx.Err(), nil)
	}
	if err := a.rt.Naming.Shutdown(ctx); err != nil {
		return shutdownError("naming", err, nil)
	}
	a.cancel()
	// 外部调用和独立执行者均已退出，注册表和创建集合不再有并发写者。
	var errs []error
	for _, p := range a.projects {
		for _, s := range p.Sessions() {
			if ctx.Err() != nil {
				return shutdownError("sessions", ctx.Err(), errs)
			}
			if err := s.Close(ctx, nil); err != nil {
				delete(a.createdSessions, s.ID())
				if ctx.Err() != nil {
					return shutdownContextError("sessions", ctx.Err(), err, errs)
				}
				errs = append(errs, err)
			}
		}
	}
	for id, pid := range a.createdSessions {
		if ctx.Err() != nil {
			return shutdownError("empty_sessions", ctx.Err(), errs)
		}
		if err := a.cleanEmpty(ctx, pid, id); err != nil {
			if ctx.Err() != nil {
				return shutdownContextError("empty_sessions", ctx.Err(), err, errs)
			}
			errs = append(errs, err)
		}
	}
	if ctx.Err() != nil {
		return shutdownError("resources", ctx.Err(), errs)
	}
	// CloseResources 将关闭 praxis.log 并恢复默认日志器；在此之前将已累计的会话关闭/清理错误落盘一次。
	if len(errs) > 0 {
		slog.Error("shutdown encountered errors before closing resources", "error", errors.Join(errs...))
	}
	a.events.close()
	if err := a.rt.CloseResources(ctx); err != nil {
		if ctx.Err() != nil {
			return shutdownContextError("resources", ctx.Err(), err, errs)
		}
		errs = append(errs, err)
	}
	return requestError(errors.Join(errs...))
}

func shutdownContextError(stage string, ctxErr, stepErr error, prior []error) error {
	if errors.Is(stepErr, ctxErr) && core.CodeOf(stepErr) == "" {
		return shutdownError(stage, stepErr, prior)
	}
	return shutdownError(stage, ctxErr, append(prior, stepErr))
}

func (a *App) cleanEmpty(ctx context.Context, pid, id string) error {
	meta, err := a.rt.Database.GetSession(ctx, pid, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil || meta.Title != "" {
		return err
	}
	empty, err := a.rt.History.IsEmptySession(ctx, id)
	if err != nil || !empty {
		return err
	}
	if err := a.rt.History.Delete(ctx, id); err != nil {
		return err
	}
	return a.rt.Database.DeleteUntitledSession(ctx, pid, id)
}

func shutdownError(stage string, cause error, prior []error) error {
	primary := requestError(cause)
	if joined := errors.Join(prior...); joined != nil {
		return fmt.Errorf(
			"shutdown incomplete at stage %s: %w (prior shutdown errors: %v)",
			stage,
			primary,
			joined,
		)
	}
	return fmt.Errorf("shutdown incomplete at stage %s: %w", stage, primary)
}
