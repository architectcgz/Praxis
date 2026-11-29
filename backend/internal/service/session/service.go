package session

import (
	"context"
	"errors"
	"praxis/internal/engine/approval"
	"praxis/internal/engine/coordinator"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/errorcode"
	"praxis/internal/identity"
	"praxis/internal/model"
	projectmodel "praxis/internal/project"
	"praxis/internal/security"
	configurationservice "praxis/internal/service/configuration"
	"sync"
	"time"
)

// ApprovalSettings 结合应用默认值与会话覆盖描述当前有效审批模式。
type ApprovalSettings struct {
	SessionID     identity.SessionID
	GlobalMode    security.ApprovalMode
	SessionMode   *security.ApprovalMode
	EffectiveMode security.ApprovalMode
}

type SessionView struct {
	Session          sessionmodel.SessionInfo
	Approval         ApprovalSettings
	PendingApprovals []approval.Approval
}

type StartRunInput struct {
	SessionID    identity.SessionID
	SubmissionID identity.TaskID
	Prompt       string
	ModelChoice  model.Choice
}

type ToolApproval = approval.Approval
type ToolDecision = approval.DecisionRequest
type ToolControl = toolexecution.ControlRequest

type ProjectStore interface {
	Get(context.Context, identity.ProjectID) (projectmodel.Project, error)
}

type SessionStore interface {
	Get(context.Context, identity.SessionID) (sessionmodel.SessionInfo, error)
	Create(context.Context, sessionmodel.SessionInfo) error
	ListByProject(context.Context, identity.ProjectID, int) ([]sessionmodel.SessionInfo, error)
	UpdateTitle(ctx context.Context, id identity.SessionID, expectedTitle, title string, at time.Time) error
	Delete(context.Context, identity.SessionID) error
	SessionLogPath(context.Context, identity.SessionID) (string, error)
	IsEmpty(context.Context, identity.SessionID) (bool, error)
}

type Dependencies struct {
	Core     *coordinator.Coordinator
	Config   *configurationservice.Service
	Projects ProjectStore
	Sessions SessionStore
}

// Service 提供会话与执行用例，不持有运行期会话句柄；执行调度由协调器负责。
type Service struct {
	core            *coordinator.Coordinator
	config          *configurationservice.Service
	projects        ProjectStore
	sessions        SessionStore
	createdMu       sync.Mutex
	createdSessions map[identity.SessionID]struct{}
}

type CreateInput struct {
	SessionID identity.SessionID
	ProjectID identity.ProjectID
}

type CreateResult struct{ Session sessionmodel.SessionInfo }

func NewService(deps Dependencies) *Service {
	return &Service{
		core:            deps.Core,
		config:          deps.Config,
		projects:        deps.Projects,
		sessions:        deps.Sessions,
		createdSessions: make(map[identity.SessionID]struct{}),
	}
}

func (s *Service) SelectSession(ctx context.Context, id identity.SessionID) (SessionView, error) {
	view, err := s.core.SelectSession(ctx, id)
	if err != nil {
		return SessionView{}, err
	}
	return SessionView{
		Session:          view.Session,
		Approval:         s.approvalSettings(view.Session),
		PendingApprovals: view.PendingApprovals,
	}, nil
}

func (s *Service) CloseSession(ctx context.Context, id identity.SessionID) error {
	return s.core.CloseSession(ctx, id)
}

func (s *Service) ListSessionsByProject(ctx context.Context, id identity.ProjectID, limit int) ([]sessionmodel.SessionInfo, error) {
	return s.sessions.ListByProject(ctx, id, limit)
}

func (s *Service) SessionLogPath(ctx context.Context, id identity.SessionID) (string, error) {
	return s.sessions.SessionLogPath(ctx, id)
}

func (s *Service) CreateSession(ctx context.Context, input CreateInput) (CreateResult, error) {
	if existing, err := s.sessions.Get(ctx, input.SessionID); err == nil {
		if existing.ProjectID != input.ProjectID {
			return CreateResult{}, errorcode.ErrRequestConflict
		}
		return CreateResult{Session: existing}, nil
	} else if !errors.Is(err, errorcode.ErrNotFound) {
		return CreateResult{}, err
	}
	project, err := s.projects.Get(ctx, input.ProjectID)
	if err != nil {
		return CreateResult{}, err
	}
	if project.State != projectmodel.ProjectActive {
		return CreateResult{}, errorcode.ErrRequestConflict
	}
	info := sessionmodel.NewSessionInfo(input.SessionID, input.ProjectID, time.Now().UTC())
	if err := s.sessions.Create(ctx, info); err != nil {
		return CreateResult{}, err
	}
	s.createdMu.Lock()
	s.createdSessions[info.ID] = struct{}{}
	s.createdMu.Unlock()
	return CreateResult{Session: info}, nil
}

func (s *Service) DeleteSession(ctx context.Context, id identity.SessionID) error {
	if err := s.core.CloseSession(ctx, id); err != nil {
		return err
	}
	if err := s.sessions.Delete(ctx, id); err != nil {
		return err
	}
	s.createdMu.Lock()
	delete(s.createdSessions, id)
	s.createdMu.Unlock()
	return nil
}

func (s *Service) RenameSession(ctx context.Context, id identity.SessionID, title string) error {
	info, err := s.sessions.Get(ctx, id)
	if err != nil {
		return err
	}
	return s.sessions.UpdateTitle(ctx, id, info.Title, title, time.Now().UTC())
}

// CleanupEmptySessions 在所有运行期会话关闭后清理本次新建且未产生日志内容的空会话。
func (s *Service) CleanupEmptySessions(ctx context.Context) error {
	s.createdMu.Lock()
	ids := make([]identity.SessionID, 0, len(s.createdSessions))
	for id := range s.createdSessions {
		ids = append(ids, id)
	}
	s.createdMu.Unlock()
	var result error
	for _, id := range ids {
		empty, err := s.sessions.IsEmpty(ctx, id)
		if errors.Is(err, errorcode.ErrNotFound) {
			continue
		}
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if empty {
			if err := s.sessions.Delete(ctx, id); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}

func (s *Service) AgentHistory(ctx context.Context, id identity.SessionID, agentID identity.AgentID, before *int64, limit int) (sessionmodel.HistoryPage, error) {
	return s.core.AgentHistory(ctx, id, agentID, before, limit)
}

func (s *Service) StartRun(ctx context.Context, input StartRunInput) (identity.RunID, error) {
	runConfig, err := s.config.Current().ResolveRunConfig(input.ModelChoice)
	if err != nil {
		return "", err
	}
	return s.core.StartRun(ctx, coordinator.StartRunInput{
		SessionID:    input.SessionID,
		SubmissionID: input.SubmissionID,
		Prompt:       input.Prompt,
	}, runConfig)
}

func (s *Service) SetApprovalMode(ctx context.Context, id identity.SessionID, mode *security.ApprovalMode) (ApprovalSettings, error) {
	info, err := s.core.SetApprovalMode(ctx, id, mode)
	if err != nil {
		return ApprovalSettings{}, err
	}
	return s.approvalSettings(info), nil
}

func (s *Service) approvalSettings(info sessionmodel.SessionInfo) ApprovalSettings {
	global := s.config.Current().GlobalApprovalMode
	return ApprovalSettings{
		SessionID:     info.ID,
		GlobalMode:    global,
		SessionMode:   info.ApprovalMode,
		EffectiveMode: security.EffectiveApprovalMode(global, info.ApprovalMode),
	}
}

func (s *Service) StopRun(ctx context.Context, sessionID identity.SessionID, runID identity.RunID) error {
	return s.core.StopRun(ctx, sessionID, runID)
}

func (s *Service) ApproveToolCall(ctx context.Context, params ToolDecision) error {
	return s.core.ApproveToolCall(ctx, params)
}

func (s *Service) DenyToolCall(ctx context.Context, params ToolDecision) error {
	return s.core.DenyToolCall(ctx, params)
}

func (s *Service) StopToolCall(ctx context.Context, request ToolControl) error {
	return s.core.StopToolCall(ctx, request)
}
