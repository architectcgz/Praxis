package bindings

import (
	"context"

	"praxis/core"
	"praxis/sdk"
)

// ProjectBindings 提供项目 CRUD、归档启用、项目下会话管理与原生目录选择框的桌面绑定。
type ProjectBindings struct {
	runtime runtimeAccess
}

// CreateProject 注册新的本地项目目录。
func (b *ProjectBindings) CreateProject(
	ctx context.Context,
	req sdk.CreateProjectRequest,
) (core.Project, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.Project{}, err
	}
	project, err := app.CreateProject(ctx, req)
	if err != nil {
		return core.Project{}, wrapBindingError(err)
	}
	return project, nil
}

// ListProjects 分页读取项目与异常项目隔离清单。
func (b *ProjectBindings) ListProjects(
	ctx context.Context,
	page core.PageRequest,
) (core.ProjectList, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.ProjectList{}, err
	}
	list, err := app.ListProjects(ctx, page)
	if err != nil {
		return core.ProjectList{}, wrapBindingError(err)
	}
	if list.Projects == nil {
		list.Projects = []core.Project{}
	}
	if list.Invalid == nil {
		list.Invalid = []core.InvalidProject{}
	}
	return list, nil
}

// GetProject 查询单个项目元数据。
func (b *ProjectBindings) GetProject(ctx context.Context, projectID string) (core.Project, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.Project{}, err
	}
	project, err := app.GetProject(ctx, projectID)
	if err != nil {
		return core.Project{}, wrapBindingError(err)
	}
	return project, nil
}

// UpdateProject 更新项目名称或启用/归档状态（已绑定目录不可变）。
func (b *ProjectBindings) UpdateProject(
	ctx context.Context,
	projectID string,
	req sdk.UpdateProjectRequest,
) (core.Project, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.Project{}, err
	}
	project, err := app.UpdateProject(ctx, projectID, req)
	if err != nil {
		return core.Project{}, wrapBindingError(err)
	}
	return project, nil
}

// DeleteProject 在无任何已登记会话占位时级联清理项目元数据与所属历史。
func (b *ProjectBindings) DeleteProject(ctx context.Context, projectID string) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.DeleteProject(ctx, projectID); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// CreateSession 在指定启用项目下创建新会话元数据，不隐式打开运行实体。
func (b *ProjectBindings) CreateSession(
	ctx context.Context,
	projectID string,
	title string,
) (core.Session, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.Session{}, err
	}
	sess, err := app.CreateSession(ctx, projectID, title)
	if err != nil {
		return core.Session{}, wrapBindingError(err)
	}
	return sess, nil
}

// ListSessions 按项目分页列出所属会话。
func (b *ProjectBindings) ListSessions(
	ctx context.Context,
	projectID string,
	page core.PageRequest,
) (core.SessionList, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return core.SessionList{}, err
	}
	list, err := app.ListSessions(ctx, projectID, page)
	if err != nil {
		return core.SessionList{}, wrapBindingError(err)
	}
	if list.Sessions == nil {
		list.Sessions = []core.Session{}
	}
	return list, nil
}

// RenameSession 按双坐标与预期原标题条件改名，无需打开会话。
func (b *ProjectBindings) RenameSession(
	ctx context.Context,
	projectID string,
	sessionID string,
	expectedTitle string,
	title string,
) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.RenameSession(ctx, projectID, sessionID, expectedTitle, title); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// SetSessionApprovalMode 修改已打开且启用项目下会话的审批模式覆盖；mode 为 nil 恢复继承全局。
func (b *ProjectBindings) SetSessionApprovalMode(
	ctx context.Context,
	projectID string,
	sessionID string,
	mode *core.ApprovalMode,
) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.SetSessionApprovalMode(ctx, projectID, sessionID, mode); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// DeleteSession 独占删除指定会话的历史与元数据并等待结果。
func (b *ProjectBindings) DeleteSession(ctx context.Context, projectID, sessionID string) error {
	app, err := b.runtime.readyApp()
	if err != nil {
		return err
	}
	if err := app.DeleteSession(ctx, projectID, sessionID); err != nil {
		return wrapBindingError(err)
	}
	return nil
}

// PickProjectDirectory 唤起原生系统目录选择框；用户取消时返回空字符串与 nil 错误。
func (b *ProjectBindings) PickProjectDirectory(ctx context.Context) (string, error) {
	if _, err := b.runtime.readyApp(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", wrapBindingError(err)
	}
	if b.runtime.desktop == nil {
		return "", wrapBindingError(core.NewError(core.ErrBindingUnavailable, nil, nil))
	}

	path, err := b.runtime.desktop.Dialog.OpenFile().
		SetTitle("选择项目目录").
		CanChooseFiles(false).
		CanChooseDirectories(true).
		AttachToWindow(b.runtime.desktop.Window.Current()).
		PromptForSingleSelection()
	// Wails 的 Windows 取消错误位于 internal 包，无法引用；仅精确匹配其错误文本，保留其他失败。
	if err != nil && err.Error() == "cancelled by user" {
		return "", nil
	}
	if err != nil {
		return "", wrapBindingError(err)
	}
	return path, nil
}
