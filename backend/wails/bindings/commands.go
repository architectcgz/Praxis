package bindings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"

	"praxis/core"
)

// SystemBindings 提供本地日志文件/项目路径在系统文件管理器中的安全定位与外部链接打开能力。
type SystemBindings struct {
	runtime runtimeAccess
}

// RevealSessionMainLog 经 SDK 核验会话归属与主日志存在性后，在系统文件管理器中选中主日志文件。
func (b *SystemBindings) RevealSessionMainLog(ctx context.Context, projectID, sessionID string) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	path, err := app.MainLogPath(ctx, projectID, sessionID)
	if err != nil {
		return wrapBindingError(err)
	}
	return b.revealPath(path)
}

// RevealPath 经 SDK 实检路径位于项目目录或当前会话私有输出目录内后，在系统文件管理器中选中目标文件。
func (b *SystemBindings) RevealPath(ctx context.Context, projectID, sessionID, rawPath string) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	resolved, err := app.ResolveRevealPath(ctx, projectID, sessionID, rawPath)
	if err != nil {
		return wrapBindingError(err)
	}
	return b.revealPath(resolved)
}

// OpenExternalURL 严格核验协议仅允许 http/https 且 Host 非空后交由系统默认浏览器打开。
func (b *SystemBindings) OpenExternalURL(ctx context.Context, rawURL string) error {
	if err := ctx.Err(); err != nil {
		return wrapBindingError(err)
	}
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed == nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" {
		return wrapBindingError(core.NewError(
			core.ErrInvalidRequest,
			map[string]any{core.ErrParamField: "url", core.ErrParamReason: "invalid"},
			errors.New("external url must use http or https with non-empty host"),
		))
	}
	if b.runtime.desktop == nil {
		return wrapBindingError(core.NewError(core.ErrBindingUnavailable, nil, nil))
	}
	if err := b.runtime.desktop.Browser.OpenURL(parsed.String()); err != nil {
		return wrapBindingError(core.NewError(
			core.ErrInternal,
			nil,
			fmt.Errorf("open external url: %w", err),
		))
	}
	return nil
}

func (b *SystemBindings) revealPath(path string) error {
	cleanPath := filepath.Clean(path)
	command, err := revealFileCommand(cleanPath)
	if err != nil {
		return wrapBindingError(core.NewError(core.ErrInternal, nil, err))
	}
	if err := command.Start(); err != nil {
		return wrapBindingError(core.NewError(
			core.ErrInternal,
			nil,
			fmt.Errorf("start file manager for %s: %w", cleanPath, err),
		))
	}
	// 文件管理器独立运行，后台回收子进程句柄避免阻塞绑定调用。
	go func() {
		if waitErr := command.Wait(); waitErr != nil {
			slog.Debug("reveal file manager exited", "error", waitErr)
		}
	}()
	return nil
}
