// Package bindings 将 backend/sdk 能力映射为 5 组 Wails 3 桌面绑定服务、强类型事件桥与脱敏错误编码出口。
package bindings

import (
	"github.com/wailsapp/wails/v3/pkg/application"

	"praxis/core"
	"praxis/sdk"
)

// Bundle 聚合全部 5 组 Wails 绑定服务与静态事件桥，由桌面宿主壳在启动时统一注册。
type Bundle struct {
	Projects *ProjectBindings
	Sessions *SessionBindings
	Runs     *RunBindings
	Models   *ModelBindings
	System   *SystemBindings
	events   *EventBridge
}

type runtimeAccess struct {
	desktop    *application.App
	app        *sdk.App
	startupErr error
}

func (r runtimeAccess) readyApp() (*sdk.App, error) {
	if r.startupErr != nil {
		return nil, wrapStartupError(r.startupErr)
	}
	if r.app == nil {
		return nil, wrapBindingError(core.NewError(core.ErrBindingUnavailable, nil, nil))
	}
	return r.app, nil
}

// New 使用 Wails 应用实例、可选已就绪的 *sdk.App 与启动错误构造全部桌面绑定与事件桥。
func New(desktop *application.App, app *sdk.App, startupErr error) *Bundle {
	access := runtimeAccess{
		desktop:    desktop,
		app:        app,
		startupErr: startupErr,
	}
	return &Bundle{
		Projects: &ProjectBindings{runtime: access},
		Sessions: &SessionBindings{runtime: access},
		Runs:     &RunBindings{runtime: access},
		Models:   &ModelBindings{runtime: access},
		System:   &SystemBindings{runtime: access},
		events:   NewEventBridge(desktop, app),
	}
}

// Services 返回显式配置受控 MarshalError 的全部 5 组 Wails 3 绑定服务。
func (b *Bundle) Services() []application.Service {
	opts := application.ServiceOptions{MarshalError: marshalBindingError}
	return []application.Service{
		application.NewServiceWithOptions(b.Projects, opts),
		application.NewServiceWithOptions(b.Sessions, opts),
		application.NewServiceWithOptions(b.Runs, opts),
		application.NewServiceWithOptions(b.Models, opts),
		application.NewServiceWithOptions(b.System, opts),
	}
}

// StartEvents 在 SDK 已就绪时建立单一静态事件通道订阅。
func (b *Bundle) StartEvents() {
	if b != nil && b.events != nil {
		b.events.Start()
	}
}

// StopEvents 幂等退订 SDK 事件并阻断后续向已关闭桌面宿主的投递。
func (b *Bundle) StopEvents() {
	if b != nil && b.events != nil {
		b.events.Stop()
	}
}
