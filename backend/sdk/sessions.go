package sdk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/core/session"
	"praxis/internal/platform"
)

type AgentSummary struct {
	ID          string             `json:"id"`
	Header      core.HistoryHeader `json:"header"`
	HasHistory  bool               `json:"hasHistory"`
	LastOutcome core.RunOutcome    `json:"lastOutcome,omitempty"`
	Totals      core.AgentTotals   `json:"totals"`
}

type ApprovalState struct {
	GlobalMode    core.ApprovalMode  `json:"globalMode"`
	SessionMode   *core.ApprovalMode `json:"sessionMode,omitempty"`
	EffectiveMode core.ApprovalMode  `json:"effectiveMode"`
}

type HistoryPage struct {
	Entries    []core.HistoryEntry
	NextCursor *int64
	HasMore    bool
}

type OpenedSession struct {
	Session   core.Session
	Primary   AgentSummary
	Subagents []AgentSummary
	History   HistoryPage
	Approval  ApprovalState
	Runtime   RuntimeSnapshot
}

func (a *App) CreateSession(ctx context.Context, pid, title string) (core.Session, error) {
	if err := a.enter(ctx); err != nil {
		return core.Session{}, err
	}
	defer a.leave()
	if !platform.ValidResourceID(pid) {
		return core.Session{}, invalid("projectId")
	}
	title = strings.TrimSpace(title)
	if !singleLine(title) {
		return core.Session{}, invalid("title")
	}
	release, err := a.reserve(pid, "", false)
	if err != nil {
		return core.Session{}, err
	}
	defer release()
	meta, err := a.rt.Database.GetProject(ctx, pid)
	if err != nil {
		return core.Session{}, err
	}
	if meta.State != core.ProjectActive {
		return core.Session{}, conflict("archived")
	}
	s := core.NewSession(platform.NewSessionID(), pid, title, time.Now())
	if err := a.rt.Database.CreateSession(ctx, s); err != nil {
		return core.Session{}, err
	}
	a.mu.Lock()
	a.createdSessions[s.ID] = pid
	a.mu.Unlock()
	return s, nil
}

func (a *App) ListSessions(ctx context.Context, pid string, page core.PageRequest) (core.SessionList, error) {
	if err := a.enter(ctx); err != nil {
		return core.SessionList{}, err
	}
	defer a.leave()
	if !platform.ValidResourceID(pid) {
		return core.SessionList{}, invalid("projectId")
	}
	if err := a.validatePage(page); err != nil {
		return core.SessionList{}, err
	}
	return a.rt.Database.ListSessions(ctx, pid, page)
}

func (a *App) SearchSessions(ctx context.Context, query string, page core.PageRequest) (core.SessionList, error) {
	if err := a.enter(ctx); err != nil {
		return core.SessionList{}, err
	}
	defer a.leave()
	query = strings.TrimSpace(query)
	if !singleLine(query) {
		return core.SessionList{}, invalid("query")
	}
	if err := a.validatePage(page); err != nil {
		return core.SessionList{}, err
	}
	return a.rt.Database.SearchSessions(ctx, query, page)
}

func (a *App) RenameSession(ctx context.Context, pid, id, expected, title string) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" || !singleLine(title) {
		return invalid("title")
	}
	if !singleLine(expected) {
		return invalid("expectedTitle")
	}
	release, err := a.reserve(pid, "", false)
	if err != nil {
		return err
	}
	defer release()
	at := time.Now().UTC()
	if err := a.rt.Database.UpdateTitle(ctx, pid, id, expected, title, at); err != nil {
		return err
	}
	a.events.emit(core.Event{
		Source:  core.EventSource{ProjectID: pid, SessionID: id},
		Payload: core.SessionTitleChanged{Title: title, UpdatedAt: at},
	})
	return nil
}

func (a *App) SetSessionApprovalMode(ctx context.Context, pid, id string, mode *core.ApprovalMode) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return err
	}
	if mode != nil && !mode.Valid() {
		return invalid("approvalMode")
	}
	s, release, err := a.acquireSession(pid, id, true)
	if err != nil {
		return err
	}
	defer release()
	return s.SetApprovalMode(ctx, mode, func(ctx context.Context) error {
		return a.rt.Database.SetApprovalMode(ctx, id, mode, time.Now().UTC())
	})
}

func (a *App) OpenSession(ctx context.Context, pid, id string) (OpenedSession, error) {
	if err := a.enter(ctx); err != nil {
		return OpenedSession{}, err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return OpenedSession{}, err
	}
	s, meta, err := a.registerOpening(ctx, pid, id)
	if err != nil {
		return OpenedSession{}, err
	}
	snap, err := s.Open(ctx, meta)
	if err != nil {
		return OpenedSession{}, err
	}
	subs := make([]AgentSummary, len(snap.Subagents))
	for i, agent := range snap.Subagents {
		subs[i] = AgentSummary(agent)
	}
	return OpenedSession{
		Session:   snap.Session,
		Primary:   AgentSummary(snap.Primary),
		Subagents: subs,
		History:   HistoryPage(snap.History),
		Approval: ApprovalState{
			GlobalMode:    snap.Approval.GlobalMode,
			SessionMode:   snap.Approval.SessionMode,
			EffectiveMode: snap.Approval.EffectiveMode,
		},
		Runtime: runtimeSnapshot(a.rt.Coordinator.ActiveSnapshot(pid, id)),
	}, nil
}

// 登记资格只覆盖元数据读取到占位发布。之后由原实例负责接管冷开期间的关闭。
func (a *App) registerOpening(ctx context.Context, pid, id string) (*session.Session, core.Session, error) {
	release, err := a.reserve(pid, id, false)
	if err != nil {
		return nil, core.Session{}, err
	}
	defer release()
	if p := a.project(pid); p != nil {
		if existing, ok := p.Session(id); ok {
			return nil, core.Session{}, conflict(existing.ConflictReason())
		}
	}
	meta, err := a.rt.Database.GetSession(ctx, pid, id)
	if err != nil {
		return nil, core.Session{}, err
	}
	p, err := a.loadProject(ctx, pid)
	if err != nil {
		return nil, core.Session{}, err
	}
	deps := a.rt.Session
	deps.OnDeregister = p.Remove
	s := session.New(p, id, deps)
	if err := p.Register(s); err != nil {
		return nil, core.Session{}, err
	}
	return s, meta, nil
}

func (a *App) acquireSession(pid, id string, write bool) (*session.Session, func(), error) {
	p := a.project(pid)
	if p == nil {
		return nil, nil, conflict("not_open")
	}
	s, ok := p.Session(id)
	if !ok {
		return nil, nil, conflict("not_open")
	}
	release, err := s.Acquire()
	if err != nil {
		return nil, nil, err
	}
	if write && !p.Active() {
		release()
		return nil, nil, conflict("archived")
	}
	return s, release, nil
}

func (a *App) ReadHistoryPage(
	ctx context.Context, pid, id, agentID string, before *int64, limit int,
) (HistoryPage, error) {
	if err := a.enter(ctx); err != nil {
		return HistoryPage{}, err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return HistoryPage{}, err
	}
	if !platform.ValidResourceID(agentID) {
		return HistoryPage{}, invalid("agentId")
	}
	if before != nil && *before < 0 {
		return HistoryPage{}, invalid("before")
	}
	if limit <= 0 || limit > a.rt.Policy.Pages.MaxHistorySize {
		return HistoryPage{}, invalid("limit")
	}
	s, release, err := a.acquireSession(pid, id, false)
	if err != nil {
		return HistoryPage{}, err
	}
	defer release()
	page, err := s.ReadHistoryPage(ctx, agentID, before, limit)
	return HistoryPage(page), err
}

func (a *App) CloseSession(ctx context.Context, pid, id string) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return err
	}
	s := a.registered(pid, id)
	if s == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return requestError(err)
	}
	op, err := s.StartClose(a.stopSession(pid, id))
	if err != nil {
		return err
	}
	return a.await(ctx, op)
}

func (a *App) registered(pid, id string) *session.Session {
	a.mu.Lock()
	p := a.projects[pid]
	gate := a.access[pid]
	var pending *session.Session
	if gate != nil {
		pending = gate.deleting
	}
	a.mu.Unlock()
	if p != nil {
		s, _ := p.Session(id)
		return s
	}
	if pending != nil && pending.ID() == id {
		return pending
	}
	return nil
}

func (a *App) stopSession(pid, id string) func(context.Context) error {
	return func(ctx context.Context) error { return a.rt.Coordinator.StopSession(ctx, pid, id) }
}

func (a *App) await(ctx context.Context, op *session.LifecycleOp) error {
	if op.IsLeader() {
		a.launch(func(work context.Context) { op.Run(work) })
	}
	return op.Wait(ctx)
}

func (a *App) DeleteSession(ctx context.Context, pid, id string) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return err
	}
	s := a.registered(pid, id)
	if err := ctx.Err(); err != nil {
		return requestError(err)
	}
	remove := func(work context.Context) error {
		// 未打开时不能从调用者传入的会话 ID 推断归属，先核验双坐标再访问历史目录。
		if _, err := a.rt.Database.GetSession(work, pid, id); err != nil {
			return err
		}
		return a.removeSession(work, pid, id)
	}
	var op *session.LifecycleOp
	var err error
	if s != nil {
		op, err = s.StartDelete(a.stopSession(pid, id), remove)
	} else {
		op, err = a.reserveDeletion(pid, id, remove)
	}
	if err != nil {
		return err
	}
	return a.await(ctx, op)
}

func (a *App) reserveDeletion(pid, id string, remove func(context.Context) error) (*session.LifecycleOp, error) {
	release, err := a.reserve(pid, id, false)
	if err != nil {
		if s := a.registered(pid, id); s != nil {
			return s.StartDelete(a.stopSession(pid, id), remove)
		}
		return nil, err
	}
	if p := a.project(pid); p != nil {
		defer release()
		if s, ok := p.Session(id); ok {
			return s.StartDelete(a.stopSession(pid, id), remove)
		}
		placeholder := session.NewDeleting(id, p.Remove)
		op, err := placeholder.StartDelete(nil, remove)
		if err != nil {
			return nil, err
		}
		if err := p.Register(placeholder); err != nil {
			return nil, err
		}
		return op, nil
	}
	// 尚无项目实体时仅暂占项目资格，禁止首次装载与保留的删除占位分属两个所有者。
	placeholder := session.NewDeleting(id, func(*session.Session) { release() })
	op, err := placeholder.StartDelete(nil, remove)
	if err != nil {
		release()
		return nil, err
	}
	a.mu.Lock()
	gate := a.access[pid]
	if gate.users != 1 || a.projects[pid] != nil {
		a.mu.Unlock()
		release()
		return nil, conflict("project_busy")
	}
	gate.deleting = placeholder
	a.mu.Unlock()
	return op, nil
}

func (a *App) removeSession(ctx context.Context, pid, id string) error {
	if err := a.rt.History.Delete(ctx, id); err != nil {
		return err
	}
	if err := a.rt.Database.DeleteSession(ctx, pid, id); err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.createdSessions, id)
	a.mu.Unlock()
	return nil
}

func (a *App) MainLogPath(ctx context.Context, pid, id string) (string, error) {
	if err := a.enter(ctx); err != nil {
		return "", err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return "", err
	}
	if _, err := a.rt.Database.GetSession(ctx, pid, id); err != nil {
		return "", err
	}
	path := a.rt.History.MainLogPath(id)
	info, err := platform.LstatFile(path)
	if errors.Is(err, platform.ErrPathNotFound) || (err == nil && info.Size() == 0) {
		return "", core.NewError(core.ErrNotFound, nil, err)
	}
	if err != nil {
		return "", core.NewError(core.ErrStorageError, nil, err)
	}
	resolved, err := platform.ResolveInRoot(a.rt.Root.Root, path)
	if err != nil {
		return "", core.NewError(core.ErrStorageError, nil, err)
	}
	return resolved, nil
}

func (a *App) ResolveRevealPath(ctx context.Context, pid, id, raw string) (string, error) {
	if err := a.enter(ctx); err != nil {
		return "", err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return "", err
	}
	if !singleLine(raw) {
		return "", invalid("path")
	}
	if _, err := a.rt.Database.GetSession(ctx, pid, id); err != nil {
		return "", err
	}
	meta, err := a.rt.Database.GetProject(ctx, pid)
	if err != nil {
		return "", err
	}
	// 项目根可能本身覆盖临时目录；转存目录下的路径必须优先按会话隔离。
	candidate, err := platform.NormalizePathInRoot(meta.Path, raw)
	if err != nil {
		candidate = raw
	}
	root := meta.Path
	output := a.rt.Root.ToolOutput
	if _, err := platform.NormalizePathInRoot(output, candidate); err == nil && filepath.IsAbs(candidate) {
		root = filepath.Join(output, id)
		if _, err := platform.LstatDir(root); err != nil {
			return "", revealError(err)
		}
	}
	path, err := platform.ResolveInRoot(root, candidate)
	if err != nil {
		return "", revealError(err)
	}
	return path, nil
}

func revealError(err error) error {
	if errors.Is(err, platform.ErrPathNotFound) || errors.Is(err, os.ErrNotExist) {
		return core.NewError(core.ErrNotFound, nil, err)
	}
	if errors.Is(err, platform.ErrInvalidPath) || errors.Is(err, platform.ErrPathOutsideRoot) ||
		errors.Is(err, platform.ErrSymlinkNotAllowed) {
		return invalid("path")
	}
	return core.NewError(core.ErrInternal, nil, err)
}
