package configuration

import (
	"context"
	"praxis/internal/agent"
	"praxis/internal/engine/coordinator"
	"praxis/internal/event"
	"praxis/internal/logging"
	"praxis/internal/model"
	"praxis/internal/provider"
	"praxis/internal/security"
	"praxis/internal/tools"
	"sync/atomic"
)

// Snapshot 完整加载后一次发布；目录、凭据路由和角色工具依赖在发布后只读。
type Snapshot struct {
	Models             *model.Catalog
	Definitions        agent.AgentDefinitions
	Tools              tools.ToolCatalog
	ModelRouter        provider.Provider
	GlobalApprovalMode security.ApprovalMode
}

func (s *Snapshot) ResolveRunConfig(choice model.Choice) (coordinator.RunConfig, error) {
	selected, err := s.Models.Get(choice)
	if err != nil {
		return coordinator.RunConfig{}, err
	}
	return coordinator.RunConfig{
		Model:              selected,
		Provider:           s.ModelRouter,
		Definitions:        s.Definitions,
		Tools:              s.Tools,
		GlobalApprovalMode: s.GlobalApprovalMode,
	}, nil
}

type ModelCatalog struct {
	Models       []model.Option
	DefaultModel model.Choice
}

// ReloadGate 在配置 I/O 期间禁止新执行准入，并将重载计入应用关闭等待。
type ReloadGate interface {
	BeginReload() (func(bool) []coordinator.SessionApprovalSnapshot, error)
}

type Dependencies struct {
	Load    func(context.Context) (*Snapshot, error)
	Gate    ReloadGate
	Emitter *event.Emitter
	Logger  *logging.Logger
}

type Service struct {
	load    func(context.Context) (*Snapshot, error)
	gate    ReloadGate
	emitter *event.Emitter
	logger  *logging.Logger
	current atomic.Pointer[Snapshot]
}

func NewService(deps Dependencies) *Service {
	return &Service{
		load:    deps.Load,
		gate:    deps.Gate,
		emitter: deps.Emitter,
		logger:  deps.Logger,
	}
}

// Initialize 仅在装配阶段调用，开放业务入口前完成首次发布。
func (s *Service) Initialize(ctx context.Context) error {
	loaded, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.current.Store(loaded)
	return nil
}

func (s *Service) Current() *Snapshot {
	return s.current.Load()
}

func (s *Service) ModelCatalog() ModelCatalog {
	current := s.Current()
	return ModelCatalog{
		Models:       current.Models.ListModels(),
		DefaultModel: current.Models.DefaultModel().DefaultChoice(),
	}
}

// Reload 加载失败保留已发布快照；门控释放不依赖加载成功。
func (s *Service) Reload(ctx context.Context) error {
	finish, err := s.gate.BeginReload()
	if err != nil {
		return err
	}
	defer func() {
		if finish != nil {
			finish(false)
		}
	}()
	loaded, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.current.Store(loaded)
	sessions := finish(true)
	finish = nil
	s.logger.Infof("application configuration reloaded")
	s.emitter.Emit(event.Event{Payload: event.ConfigurationUpdated{
		Models:       loaded.Models.ListModels(),
		DefaultModel: loaded.Models.DefaultModel().DefaultChoice(),
	}})
	for _, session := range sessions {
		s.emitter.Emit(event.Event{
			Source: event.EventSource{SessionID: session.SessionID},
			Payload: event.SessionApprovalUpdated{
				GlobalMode:    loaded.GlobalApprovalMode,
				SessionMode:   session.ApprovalOverride,
				EffectiveMode: security.EffectiveApprovalMode(loaded.GlobalApprovalMode, session.ApprovalOverride),
			},
		})
	}
	return nil
}
