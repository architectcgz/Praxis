// Package wails 提供极薄的 Wails 3 桌面宿主壳，仅依赖 backend/sdk 与 backend/core。
package wails

import (
	"context"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"praxis/core"
	"praxis/sdk"
	"praxis/wails/bindings"
)

const (
	appName             = "Praxis"
	singleInstanceID    = "com.dimisionreduction.praxis"
	defaultWindowWidth  = 1280
	defaultWindowHeight = 800
	minWindowWidth      = 960
	minWindowHeight     = 640
	shutdownTimeout     = 30 * time.Second
)

// App 管理 Wails 3 桌面窗口生命周期、原生单实例唤起、启动容错与 SDK 有序退出。
type App struct {
	assets fs.FS

	mu     sync.Mutex
	window *application.WebviewWindow
}

// NewApp 使用嵌入的前端静态资源构造桌面宿主壳。
func NewApp(assets fs.FS) *App {
	return &App{assets: assets}
}

// Run 启动 Wails 3 主循环：先通过原生 SingleInstance 排他启动，再打开 SDK、注册 5 组服务与事件桥；
// 若启动配置或存储异常则保留 startupError 照常打开窗口供前端展示修复指引。
func (a *App) Run() error {
	desktop := application.New(application.Options{
		Name: appName,
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(a.assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               singleInstanceID,
			OnSecondInstanceLaunch: a.focusMainWindow,
		},
	})

	sdkApp, startupErr := sdk.Open(desktop.Context(), sdk.Options{})
	if startupErr != nil {
		// 若启动失败在 OpenLogger 之后发生，bootstrap 已向 praxis.log 写入一次并恢复默认日志器；
		// 此处向默认日志器（stderr）输出，兜底 OpenLogger 自身失败场景且不重复写入 praxis.log。
		slog.Error("desktop sdk open failed", "code", core.CodeOf(startupErr), "error", startupErr)
	}

	bundle := bindings.New(desktop, sdkApp, startupErr)
	for _, service := range bundle.Services() {
		desktop.RegisterService(service)
	}
	bundle.StartEvents()

	// Run 提前返回与正常退出共用一次幂等收尾，确保事件桥与 SDK 按序关闭。
	shutdown := sync.OnceFunc(func() {
		bundle.StopEvents()
		if sdkApp == nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := sdkApp.Close(closeCtx); err != nil {
			slog.Error("desktop sdk close failed", "code", core.CodeOf(err), "error", err)
		}
	})
	desktop.OnShutdown(shutdown)
	defer shutdown()

	win := desktop.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     appName,
		Width:     defaultWindowWidth,
		Height:    defaultWindowHeight,
		MinWidth:  minWindowWidth,
		MinHeight: minWindowHeight,
		URL:       "/",
	})
	a.mu.Lock()
	a.window = win
	a.mu.Unlock()

	return desktop.Run()
}

func (a *App) focusMainWindow(_ application.SecondInstanceData) {
	a.mu.Lock()
	win := a.window
	a.mu.Unlock()
	if win == nil {
		return
	}
	if win.IsMinimised() {
		win.UnMinimise()
	}
	win.Show()
	win.Focus()
}
