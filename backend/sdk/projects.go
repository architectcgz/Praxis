package sdk

import (
	"context"
	"errors"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/core/project"
	"praxis/internal/core/session"
	"praxis/internal/platform"
	"praxis/internal/storage/sqlite"
)

type CreateProjectRequest struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type UpdateProjectRequest struct {
	Name  *string            `json:"name,omitempty"`
	State *core.ProjectState `json:"state,omitempty"`
}

// projectAccess 仅在项目操作期间存在。项目变更排他；不同会话登记可并行，单个身份不跨删除复用。
type projectAccess struct {
	exclusive bool
	users     int
	opening   map[string]bool
	deleting  map[string]*session.Session
	claiming  map[string]int
}

func (a *App) reserve(pid, opening string, exclusive bool) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	gate := a.access[pid]
	if gate == nil {
		gate = &projectAccess{
			opening:  make(map[string]bool),
			deleting: make(map[string]*session.Session),
			claiming: make(map[string]int),
		}
		a.access[pid] = gate
	} else if exclusive || gate.exclusive {
		return nil, conflict("project_busy")
	}
	if opening != "" {
		if gate.deleting[opening] != nil || gate.claiming[opening] > 0 {
			return nil, conflict("deleting")
		}
		if gate.opening[opening] {
			return nil, conflict("opening")
		}
		gate.opening[opening] = true
	}
	gate.users++
	gate.exclusive = exclusive
	return func() {
		a.mu.Lock()
		delete(gate.opening, opening)
		gate.users--
		if gate.users == 0 {
			delete(a.access, pid)
		}
		a.mu.Unlock()
	}, nil
}

func (a *App) project(pid string) *project.Project {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.projects[pid]
}

// loadProject 仅在冷开持有登记资格时使用。并发打开不同会话时，先发布的实例拥有注册表。
func (a *App) loadProject(ctx context.Context, pid string) (*project.Project, error) {
	if p := a.project(pid); p != nil {
		return p, nil
	}
	meta, err := a.rt.Database.GetProject(ctx, pid)
	if err != nil {
		return nil, err
	}
	candidate := project.New(meta)
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.projects[pid]; p != nil {
		return p, nil
	}
	a.projects[pid] = candidate
	return candidate, nil
}

func (a *App) CreateProject(ctx context.Context, req CreateProjectRequest) (core.Project, error) {
	if err := a.enter(ctx); err != nil {
		return core.Project{}, err
	}
	defer a.leave()
	name := strings.TrimSpace(req.Name)
	if name == "" || !singleLine(name) {
		return core.Project{}, invalid("name")
	}
	path, err := projectPath(req.Path)
	if err != nil {
		return core.Project{}, err
	}
	value := core.NewProject(platform.NewProjectID(), name, path, time.Now())
	if err := a.rt.Database.CreateProject(ctx, value); err != nil {
		return core.Project{}, requestError(err)
	}
	return value, nil
}

func (a *App) ListProjects(ctx context.Context, page core.PageRequest) (core.ProjectList, error) {
	if err := a.enter(ctx); err != nil {
		return core.ProjectList{}, err
	}
	defer a.leave()
	if err := validatePage(page); err != nil {
		return core.ProjectList{}, err
	}
	list, err := a.rt.Database.ListProjects(ctx, page)
	if err != nil {
		return core.ProjectList{}, requestError(err)
	}
	return list, nil
}

func (a *App) GetProject(ctx context.Context, pid string) (core.Project, error) {
	if err := a.enter(ctx); err != nil {
		return core.Project{}, err
	}
	defer a.leave()
	if !platform.ValidResourceID(pid) {
		return core.Project{}, invalid("projectId")
	}
	meta, err := a.rt.Database.GetProject(ctx, pid)
	if err != nil {
		return core.Project{}, requestError(err)
	}
	return meta, nil
}

func (a *App) UpdateProject(ctx context.Context, pid string, req UpdateProjectRequest) (core.Project, error) {
	if err := a.enter(ctx); err != nil {
		return core.Project{}, err
	}
	defer a.leave()
	if !platform.ValidResourceID(pid) {
		return core.Project{}, invalid("projectId")
	}
	if req.Name == nil && req.State == nil {
		return core.Project{}, invalid("project")
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || !singleLine(name) {
			return core.Project{}, invalid("name")
		}
		req.Name = &name
	}
	if req.State != nil && !req.State.Valid() {
		return core.Project{}, invalid("state")
	}
	release, err := a.reserve(pid, "", true)
	if err != nil {
		return core.Project{}, err
	}
	defer release()
	updated, err := a.updateProject(ctx, pid, req)
	if err != nil {
		return core.Project{}, requestError(err)
	}
	return updated, nil
}

func (a *App) updateProject(ctx context.Context, pid string, req UpdateProjectRequest) (core.Project, error) {
	p := a.project(pid)
	if req.State != nil && *req.State == core.ProjectArchived && p != nil && p.HasSessions() {
		return core.Project{}, conflict("sessions_open")
	}
	updated, err := a.rt.Database.UpdateProject(ctx, pid, sqlite.ProjectUpdate{
		Name:      req.Name,
		State:     req.State,
		UpdatedAt: time.Now().UTC(),
	})
	if err == nil && p != nil && req.State != nil {
		p.SetState(updated.State)
	}
	return updated, err
}

func (a *App) DeleteProject(ctx context.Context, pid string) error {
	if err := a.enter(ctx); err != nil {
		return err
	}
	defer a.leave()
	if !platform.ValidResourceID(pid) {
		return invalid("projectId")
	}
	release, err := a.reserve(pid, "", true)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		release()
		return requestError(err)
	}
	done := make(chan error, 1)
	a.launch(func(work context.Context) {
		err := a.deleteProject(work, pid)
		release()
		done <- err
	})
	select {
	case err := <-done:
		return requestError(err)
	case <-ctx.Done():
		return requestError(ctx.Err())
	}
}

func (a *App) deleteProject(ctx context.Context, pid string) error {
	_, err := a.updateProject(ctx, pid, UpdateProjectRequest{State: new(core.ProjectArchived)})
	if err != nil {
		return err
	}
	// 后台命名仍可能推进更新时间，清理只按不可变的会话 ID 续页。
	var afterID string
	var errs []error
	for {
		batch, err := a.rt.Database.SessionsForRemoval(ctx, pid, afterID, listPageLimit)
		if err != nil {
			errs = append(errs, err)
			break
		}
		for _, meta := range batch.Sessions {
			if err := a.removeSession(ctx, pid, meta.ID); err != nil {
				errs = append(errs, err)
			}
		}
		if batch.Next == nil {
			break
		}
		afterID = batch.Next.ID
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := a.rt.Database.DeleteProject(ctx, pid); err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.projects, pid)
	a.mu.Unlock()
	return nil
}
