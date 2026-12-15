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

type ApprovalState struct {
	GlobalMode    core.ApprovalMode  `json:"globalMode"`
	SessionMode   *core.ApprovalMode `json:"sessionMode,omitempty"`
	EffectiveMode core.ApprovalMode  `json:"effectiveMode"`
}

type OpenedSession struct {
	Session   core.Session
	Primary   core.AgentSummary
	Subagents []core.AgentSummary
	History   core.HistoryPage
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
		return core.Session{}, requestError(err)
	}
	if meta.State != core.ProjectActive {
		return core.Session{}, archivedProject()
	}
	s := core.NewSession(platform.NewSessionID(), pid, title, time.Now())
	if err := a.rt.Database.CreateSession(ctx, s); err != nil {
		return core.Session{}, requestError(err)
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
	if err := validatePage(page); err != nil {
		return core.SessionList{}, err
	}
	list, err := a.rt.Database.ListSessions(ctx, pid, page)
	if err != nil {
		return core.SessionList{}, requestError(err)
	}
	return list, nil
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
	if err := validatePage(page); err != nil {
		return core.SessionList{}, err
	}
	list, err := a.rt.Database.SearchSessions(ctx, query, page)
	if err != nil {
		return core.SessionList{}, requestError(err)
	}
	return list, nil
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
		return requestError(err)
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
	return requestError(s.SetApprovalMode(ctx, mode, func(ctx context.Context) error {
		return a.rt.Database.SetApprovalMode(ctx, id, mode, time.Now().UTC())
	}))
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
		return OpenedSession{}, requestError(err)
	}
	snap, err := s.Open(ctx, meta)
	if err != nil {
		return OpenedSession{}, requestError(err)
	}
	return OpenedSession{
		Session:   snap.Session,
		Primary:   snap.Primary,
		Subagents: snap.Subagents,
		History:   snap.History,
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
		return nil, nil, archivedProject()
	}
	return s, release, nil
}

func archivedProject() error {
	return core.NewError(core.ErrProjectInvalid, map[string]any{core.ErrParamReason: "archived"}, nil)
}

func (a *App) ReadHistoryPage(
	ctx context.Context, pid, id, agentID string, before *int64, limit int,
) (core.HistoryPage, error) {
	if err := a.enter(ctx); err != nil {
		return core.HistoryPage{}, err
	}
	defer a.leave()
	if err := coordinates(pid, id); err != nil {
		return core.HistoryPage{}, err
	}
	if !platform.ValidResourceID(agentID) {
		return core.HistoryPage{}, invalid("agentId")
	}
	if before != nil && *before < 0 {
		return core.HistoryPage{}, invalid("before")
	}
	if limit <= 0 || limit > maxHistoryPageSize {
		return core.HistoryPage{}, invalid("limit")
	}
	s, release, err := a.acquireSession(pid, id, false)
	if err != nil {
		return core.HistoryPage{}, err
	}
	defer release()
	page, err := s.ReadHistoryPage(ctx, agentID, before, limit)
	if err != nil {
		return core.HistoryPage{}, requestError(err)
	}
	return page, nil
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
		pending = gate.deleting[id]
	}
	a.mu.Unlock()
	if pending != nil || p == nil {
		return pending
	}
	s, _ := p.Session(id)
	return s
}

func (a *App) stopSession(pid, id string) func(context.Context) error {
	return func(ctx context.Context) error { return a.rt.Coordinator.StopSession(ctx, pid, id) }
}

func (a *App) await(ctx context.Context, op *session.LifecycleOp) error {
	if op.IsLeader() {
		a.launch(func(work context.Context) { op.Run(work) })
	}
	return requestError(op.Wait(ctx))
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
	release, err := a.reserve(pid, "", false)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	gate := a.access[pid]
	if pending := gate.deleting[id]; pending != nil {
		a.mu.Unlock()
		release()
		return pending.StartDelete(nil, remove)
	}
	if gate.opening[id] {
		a.mu.Unlock()
		release()
		return nil, conflict("opening")
	}
	p := a.projects[pid]
	if p == nil {
		// 即使另一个会话随后首次加载项目，当前身份仍由这个占位独占到注销。
		placeholder := session.NewDeleting(id, func(*session.Session) {
			a.mu.Lock()
			delete(gate.deleting, id)
			a.mu.Unlock()
			release()
		})
		gate.deleting[id] = placeholder
		a.mu.Unlock()
		return placeholder.StartDelete(nil, remove)
	}
	// 发布到项目的短暂窗口只阻止同一身份冷开。并发删除由项目原子选出同一个实例。
	gate.claiming[id]++
	a.mu.Unlock()
	s := p.ClaimDeletion(session.NewDeleting(id, p.Remove))
	a.mu.Lock()
	gate.claiming[id]--
	a.mu.Unlock()
	release()
	return s.StartDelete(a.stopSession(pid, id), remove)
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
		return "", requestError(err)
	}
	path := a.rt.History.MainLogPath(id)
	info, err := platform.LstatFile(path)
	if errors.Is(err, platform.ErrPathNotFound) || errors.Is(err, os.ErrNotExist) {
		return "", core.NewError(core.ErrNotFound, nil, err)
	}
	if err != nil {
		return "", core.NewError(core.ErrStorageError, nil, err)
	}
	if info.Size() == 0 {
		return "", core.NewError(core.ErrNotFound, nil, errors.New("session main log is empty"))
	}
	resolved, err := platform.ResolveInRoot(a.rt.Root.Root, path)
	if err != nil {
		if errors.Is(err, platform.ErrPathNotFound) || errors.Is(err, os.ErrNotExist) {
			return "", core.NewError(core.ErrNotFound, nil, err)
		}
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
		return "", requestError(err)
	}
	meta, err := a.rt.Database.GetProject(ctx, pid)
	if err != nil {
		return "", requestError(err)
	}
	candidate, err := platform.NormalizePath(meta.Path, raw)
	if err != nil {
		return "", revealError(err)
	}
	output := a.rt.Root.ToolOutput
	realOutput, err := filepath.EvalSymlinks(output)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", revealError(err)
	}
	// 命中工具转存目录（或其真实别名）时，仍严格隔离至当前会话私有子目录，禁止跨会话定位。
	if resolved, handled, err := resolveSessionToolOutput(candidate, id, output, realOutput); handled {
		if err != nil {
			return "", revealError(err)
		}
		return resolved, nil
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", revealError(err)
	}
	resolved = filepath.Clean(resolved)
	if sessionPath, handled, err := resolveSessionToolOutput(resolved, id, output, realOutput); handled {
		if err != nil {
			return "", revealError(err)
		}
		return sessionPath, nil
	}
	return candidate, nil
}

func resolveSessionToolOutput(candidate, sessionID, output, realOutput string) (string, bool, error) {
	for _, dir := range []string{output, realOutput} {
		if dir == "" {
			continue
		}
		if _, err := platform.NormalizePathInRoot(dir, candidate); err != nil {
			continue
		}
		sessionDir := filepath.Join(dir, sessionID)
		if _, err := platform.LstatDir(sessionDir); err != nil {
			return "", true, err
		}
		resolved, err := platform.ResolveInRoot(sessionDir, candidate)
		return resolved, true, err
	}
	return "", false, nil
}

func revealError(err error) error {
	if errors.Is(err, platform.ErrPathNotFound) || errors.Is(err, os.ErrNotExist) {
		return core.NewError(core.ErrNotFound, nil, err)
	}
	if errors.Is(err, platform.ErrInvalidPath) ||
		errors.Is(err, platform.ErrPathOutsideRoot) ||
		errors.Is(err, platform.ErrSymlinkNotAllowed) ||
		errors.Is(err, platform.ErrNotDirectory) {
		return core.NewError(core.ErrInvalidRequest, map[string]any{core.ErrParamField: "path"}, err)
	}
	return core.NewError(core.ErrStorageError, nil, err)
}
