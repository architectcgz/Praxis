import { useMemo } from 'react'
import {
    AlertTriangle,
    Archive,
    ArrowRight,
    ChevronDown,
    FolderOpen,
    FolderPlus,
    LoaderCircle,
    MessageSquarePlus,
    PanelLeftClose,
    RefreshCw,
    Search,
    X,
} from 'lucide-react'
import { formatRpcFailure, type Project } from '../../api'
import { AsyncStateView, type AsyncViewState } from '../../components/ui'
import { useSessionCatalog } from '../session/useSessionCatalog'
import { filterProjects, partitionProjects } from './projectGroups'
import { SessionActions } from './SessionActions'
import type { ProjectPanelProps } from './types'

const DEFAULT_EXPANDED_ACTIVE_PROJECTS = 3

/**
 * 桌面侧栏与窄窗抽屉共用的项目/会话目录：
 * - 按状态分区展示启用项目与归档区，展开项目时按项目独立分页并支持续页；
 * - 跨项目搜索直连 searchSessions 分页接口，即使所属项目未在当前目录页也能以双坐标打开会话；
 * - 独立区分“正在关闭”与“正在删除”互斥状态，不互相升级。
 */
export function ProjectsPanel({
    projects,
    projectsById,
    invalidProjects,
    projectsLoading,
    projectsLoaded,
    projectsHasMore,
    projectsLoadingMore,
    projectsError,
    sessionsCount,
    selectedSessionID,
    selectedProjectID,
    activeProjectID,
    closingSessionIds,
    deletingSessionIds,
    deletingProjectIds,
    updatingProjectIds,
    lookupID,
    searchOpen,
    searchSessions,
    searchLoading,
    searchLoaded,
    searchHasMore,
    searchLoadingMore,
    searchError,
    collapsedProjects,
    archivedOpen,
    busy,
    actionsDisabled,
    onLookupChange,
    onLoadSession,
    onToggleSearch,
    onRetryCatalog,
    onLoadMoreProjects,
    onLoadMoreSearch,
    onRetrySearch,
    onOpenProject,
    onOpenSession,
    onSelectProject,
    onSelectSession,
    onToggleProject,
    onToggleArchived,
    onDeleteSession,
    onRenameSession,
    onRevealSessionFile,
    onCloseNavigation,
    onInnerModalChange,
}: ProjectPanelProps) {
    const query = searchOpen ? lookupID.trim() : ''
    const { active: activeProjects, archived: archivedProjects } = useMemo(
        () => partitionProjects(projects),
        [projects],
    )
    const matchedProjects = useMemo(
        () => (query ? filterProjects(projects, query) : []),
        [projects, query],
    )

    const listState: AsyncViewState = !projectsLoaded && projectsLoading
        ? {
            status: 'loading',
            label: '正在加载项目目录',
        }
        : projectsError && projects.length === 0 && invalidProjects.length === 0
            ? {
                status: 'error',
                title: '加载项目目录失败',
                error: projectsError,
                onRetry: onRetryCatalog,
                retryLabel: '重试加载',
            }
            : projects.length === 0 && invalidProjects.length === 0 && sessionsCount === 0
                ? {
                    status: 'empty',
                    content: (
                        <div className="projects-empty-state">
                            <p className="muted-copy">还没有注册任何本地项目目录。</p>
                            <button
                                className="quiet-button"
                                type="button"
                                onClick={onOpenProject}
                                disabled={busy || actionsDisabled}
                            >
                                <FolderPlus size={14} strokeWidth={1.8} aria-hidden="true" />
                                <span>注册项目</span>
                            </button>
                        </div>
                    ),
                }
                : { status: 'ready' }

    const searchState: AsyncViewState = searchLoading && !searchLoaded
        ? {
            status: 'loading',
            label: '正在跨项目搜索会话',
        }
        : searchError && searchSessions.length === 0
            ? {
                status: 'error',
                title: '搜索会话失败',
                error: searchError,
                onRetry: onRetrySearch,
                retryLabel: '重试搜索',
            }
            : searchSessions.length === 0 && matchedProjects.length === 0
                ? {
                    status: 'empty',
                    content: (
                        <p className="muted-copy">没有匹配的项目或会话，请检查关键字或完整会话 ID。</p>
                    ),
                }
                : { status: 'ready' }

    const projectCountLabel = `${projects.length}${projectsHasMore ? '+' : ''}`

    const resolveCollapsed = (project: Project, index: number, isArchivedSection: boolean): boolean => {
        if (project.id in collapsedProjects) {
            return collapsedProjects[project.id]
        }
        if (project.id === selectedProjectID || project.id === activeProjectID) {
            return false
        }
        if (isArchivedSection) {
            return true
        }
        return index >= DEFAULT_EXPANDED_ACTIVE_PROJECTS
    }

    return (
        <aside className="sidebar side projects-panel" id="workspace-navigation" aria-labelledby="workspace-navigation-title">
            <div className="sidebar-heading side-head">
                <span className="section-label" id="workspace-navigation-title">项目</span>
                <div className="sidebar-tools tools">
                    <span className="sidebar-count">{projectCountLabel}</span>
                    <button
                        className="icon-button"
                        type="button"
                        title="新建项目"
                        aria-label="新建项目"
                        onClick={onOpenProject}
                        disabled={busy || actionsDisabled}
                    >
                        <FolderPlus size={16} strokeWidth={1.8} aria-hidden="true" />
                    </button>
                    <button
                        className={`icon-button ${searchOpen ? 'active' : ''}`}
                        type="button"
                        title="跨项目搜索会话或按会话 ID 定位"
                        aria-label={searchOpen ? '关闭跨项目搜索' : '跨项目搜索会话或项目'}
                        aria-expanded={searchOpen}
                        onClick={onToggleSearch}
                    >
                        <Search size={16} strokeWidth={1.8} aria-hidden="true" />
                    </button>
                    {onCloseNavigation && (
                        <button
                            className="icon-button"
                            type="button"
                            title="收起项目目录 (Ctrl+K)"
                            aria-label="收起项目目录"
                            onClick={onCloseNavigation}
                        >
                            <PanelLeftClose size={16} strokeWidth={1.8} aria-hidden="true" />
                        </button>
                    )}
                </div>
            </div>

            {searchOpen && (
                <form className="session-lookup" onSubmit={onLoadSession}>
                    <label htmlFor="session-id">跨项目搜索标题或会话 ID</label>
                    <div className="lookup-row">
                        <div className="lookup-input-wrap">
                            <input
                                id="session-id"
                                value={lookupID}
                                onChange={(event) => onLookupChange(event.target.value)}
                                placeholder="会话标题、会话 ID 或项目名"
                                autoComplete="off"
                                autoFocus
                            />
                            {lookupID && (
                                <button
                                    className="icon-button lookup-clear"
                                    type="button"
                                    title="清空搜索"
                                    aria-label="清空搜索"
                                    onClick={() => onLookupChange('')}
                                >
                                    <X size={13} strokeWidth={1.8} aria-hidden="true" />
                                </button>
                            )}
                        </div>
                        <button
                            className="lookup-button"
                            type="submit"
                            title="打开匹配会话"
                            aria-label="打开匹配会话"
                            disabled={!lookupID.trim() || busy || actionsDisabled}
                        >
                            <ArrowRight size={16} strokeWidth={1.8} aria-hidden="true" />
                        </button>
                    </div>
                </form>
            )}

            <div className="scroll-region scroll">
                {invalidProjects.length > 0 && (
                    <section className="invalid-projects-banner" role="alert" aria-label="损坏项目配置提示">
                        <div className="invalid-projects-head">
                            <AlertTriangle size={14} strokeWidth={1.9} aria-hidden="true" />
                            <strong>发现 {invalidProjects.length} 个损坏的项目记录</strong>
                        </div>
                        <ul className="invalid-projects-list">
                            {invalidProjects.map((item, index) => (
                                <li key={`${item.id}-${item.path}-${index}`}>
                                    <code>{item.path || item.id}</code>
                                    <span>{formatRpcFailure(item.error)}</span>
                                </li>
                            ))}
                        </ul>
                    </section>
                )}

                {query ? (
                    <AsyncStateView state={searchState} compact>
                        <div className="search-results-section">
                            {matchedProjects.length > 0 && (
                                <div className="search-results-group">
                                    <span className="search-results-heading">匹配的项目</span>
                                    <div className="project-list">
                                        {matchedProjects.map((project) => {
                                            const archived = project.state === 'archived'
                                            const selected = project.id === selectedProjectID
                                            const deleting = deletingProjectIds.has(project.id)
                                            return (
                                                <button
                                                    key={project.id}
                                                    type="button"
                                                    className={`search-project-row ${selected ? 'selected' : ''}`}
                                                    disabled={deleting}
                                                    onClick={() => onSelectProject(project)}
                                                >
                                                    <FolderOpen size={14} strokeWidth={1.8} aria-hidden="true" />
                                                    <span className="search-project-copy">
                                                        <strong>
                                                            {project.name}
                                                            {archived && (
                                                                <span className="project-state-chip">已归档</span>
                                                            )}
                                                        </strong>
                                                        <small>{project.path}</small>
                                                    </span>
                                                </button>
                                            )
                                        })}
                                    </div>
                                </div>
                            )}

                            {searchSessions.length > 0 && (
                                <div className="search-results-group">
                                    <span className="search-results-heading">
                                        匹配的会话（{searchSessions.length}{searchHasMore ? '+' : ''}）
                                    </span>
                                    <div className="session-list is-search-list">
                                        {searchSessions.map((item) => {
                                            const { id, projectId, title } = item
                                            const project = projectsById.get(projectId)
                                            const sessionTitle = item.title || '未命名会话'
                                            const sessionClosing = closingSessionIds.has(item.id)
                                            const sessionDeleting = deletingSessionIds.has(item.id)
                                            const projectBusy = deletingProjectIds.has(item.projectId)
                                                || updatingProjectIds.has(item.projectId)
                                            const rowDisabled = projectBusy || sessionClosing || sessionDeleting
                                            const archived = project?.state === 'archived'
                                            const classes = sessionRowClasses(id === selectedSessionID, rowDisabled)
                                            const projectLabel = project ? project.name : `项目 ${item.projectId}`
                                            const statusTooltip = sessionClosing
                                                ? '会话正在关闭中'
                                                : sessionDeleting
                                                    ? '会话正在删除中'
                                                    : projectBusy
                                                        ? '所属项目正在变更中'
                                                        : `${sessionTitle} · ${projectLabel}`

                                            return (
                                                <div
                                                    className={`${classes} is-search-row`}
                                                    key={id}
                                                >
                                                    <button
                                                        className="session-row-select"
                                                        type="button"
                                                        disabled={rowDisabled}
                                                        title={statusTooltip}
                                                        onClick={() => onSelectSession(projectId, id, title)}
                                                    >
                                                        <span className="session-row-copy">
                                                            <strong className="name">{sessionTitle}</strong>
                                                            <small className="search-session-meta">
                                                                <span>{projectLabel}</span>
                                                                {archived && (
                                                                    <span className="project-state-chip">已归档</span>
                                                                )}
                                                                <SessionStatus
                                                                    closing={sessionClosing}
                                                                    deleting={sessionDeleting}
                                                                />
                                                            </small>
                                                        </span>
                                                    </button>
                                                    <SessionActions
                                                        title={item.title}
                                                        busy={busy || rowDisabled}
                                                        disabled={busy || actionsDisabled || rowDisabled}
                                                        onDelete={() => onDeleteSession(projectId, id)}
                                                        onRename={(expected, next) =>
                                                            onRenameSession(projectId, id, expected, next)
                                                        }
                                                        onRevealFile={() => onRevealSessionFile(projectId, id)}
                                                        onModalOpenChange={onInnerModalChange}
                                                    />
                                                </div>
                                            )
                                        })}
                                    </div>
                                </div>
                            )}

                            {searchError && searchSessions.length > 0 && (
                                <div className="project-sessions-error" role="alert">
                                    <span>{searchError.message}</span>
                                    <button type="button" className="quiet-button" onClick={onRetrySearch}>
                                        重试搜索
                                    </button>
                                </div>
                            )}
                            {searchHasMore && (
                                <button
                                    className="catalog-load-more"
                                    type="button"
                                    disabled={searchLoadingMore}
                                    onClick={onLoadMoreSearch}
                                >
                                    {searchLoadingMore && (
                                        <LoaderCircle size={13} className="is-spinning" aria-hidden="true" />
                                    )}
                                    <span>{searchLoadingMore ? '正在加载更多结果…' : '加载更多搜索结果'}</span>
                                </button>
                            )}
                        </div>
                    </AsyncStateView>
                ) : (
                    <AsyncStateView state={listState} compact>
                        <div className="project-list">
                            {activeProjects.map((project, index) => (
                                <ProjectSection
                                    key={project.id}
                                    project={project}
                                    collapsed={resolveCollapsed(project, index, false)}
                                    selectedSessionID={selectedSessionID}
                                    selectedProjectID={selectedProjectID}
                                    activeProjectID={activeProjectID}
                                    closingSessionIds={closingSessionIds}
                                    deletingSessionIds={deletingSessionIds}
                                    projectDeleting={deletingProjectIds.has(project.id)}
                                    projectUpdating={updatingProjectIds.has(project.id)}
                                    busy={busy}
                                    actionsDisabled={actionsDisabled}
                                    onSelectSession={onSelectSession}
                                    onSelectProject={onSelectProject}
                                    onToggleProject={onToggleProject}
                                    onOpenSession={onOpenSession}
                                    onDeleteSession={onDeleteSession}
                                    onRenameSession={onRenameSession}
                                    onRevealSessionFile={onRevealSessionFile}
                                    onInnerModalChange={onInnerModalChange}
                                />
                            ))}
                        </div>

                        {archivedProjects.length > 0 && (
                            <section className="archived-projects-section" aria-label="归档区">
                                <button
                                    className="archived-section-toggle"
                                    type="button"
                                    aria-expanded={archivedOpen}
                                    onClick={onToggleArchived}
                                >
                                    <span
                                        className={`project-chevron ${archivedOpen ? '' : 'collapsed'}`}
                                        aria-hidden="true"
                                    >
                                        <ChevronDown size={14} strokeWidth={2.2} />
                                    </span>
                                    <Archive size={14} strokeWidth={1.8} aria-hidden="true" />
                                    <span className="archived-section-label">归档区</span>
                                    <span className="project-count count">{archivedProjects.length}</span>
                                </button>
                                {archivedOpen && (
                                    <div className="project-list archived-project-list">
                                        {archivedProjects.map((project, index) => (
                                            <ProjectSection
                                                key={project.id}
                                                project={project}
                                                collapsed={resolveCollapsed(project, index, true)}
                                                selectedSessionID={selectedSessionID}
                                                selectedProjectID={selectedProjectID}
                                                activeProjectID={activeProjectID}
                                                closingSessionIds={closingSessionIds}
                                                deletingSessionIds={deletingSessionIds}
                                                projectDeleting={deletingProjectIds.has(project.id)}
                                                projectUpdating={updatingProjectIds.has(project.id)}
                                                busy={busy}
                                                actionsDisabled={actionsDisabled}
                                                onSelectSession={onSelectSession}
                                                onSelectProject={onSelectProject}
                                                onToggleProject={onToggleProject}
                                                onOpenSession={onOpenSession}
                                                onDeleteSession={onDeleteSession}
                                                onRenameSession={onRenameSession}
                                                onRevealSessionFile={onRevealSessionFile}
                                                onInnerModalChange={onInnerModalChange}
                                            />
                                        ))}
                                    </div>
                                )}
                            </section>
                        )}

                        {projectsHasMore && (
                            <button
                                className="catalog-load-more"
                                type="button"
                                disabled={projectsLoadingMore}
                                onClick={onLoadMoreProjects}
                            >
                                {projectsLoadingMore && (
                                    <LoaderCircle size={13} className="is-spinning" aria-hidden="true" />
                                )}
                                <span>{projectsLoadingMore ? '正在加载更多项目…' : '加载更多项目'}</span>
                            </button>
                        )}
                    </AsyncStateView>
                )}
            </div>
        </aside>
    )
}

function sessionRowClasses(selected: boolean, disabled: boolean) {
    return `session-row sess${selected ? ' selected' : ''}${disabled ? ' is-disabled' : ''}`
}

function SessionStatus({ closing, deleting }: { closing: boolean; deleting: boolean }) {
    if (deleting) return <span className="session-state-chip is-danger">正在删除</span>
    if (closing) return <span className="session-state-chip">正在关闭</span>
    return null
}

type ProjectSectionProps = {
    project: Project
    collapsed: boolean
    selectedSessionID: string
    selectedProjectID: string
    activeProjectID: string
    closingSessionIds: ReadonlySet<string>
    deletingSessionIds: ReadonlySet<string>
    projectDeleting: boolean
    projectUpdating: boolean
    busy: boolean
    actionsDisabled: boolean
    onSelectSession: (projectId: string, sessionId: string, title?: string) => void
    onSelectProject: (project: Project) => void
    onToggleProject: (id: string, nextCollapsed: boolean) => void
    onOpenSession: (project: Project) => void
    onDeleteSession: (projectId: string, sessionId: string) => Promise<boolean>
    onRenameSession: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealSessionFile: (projectId: string, sessionId: string) => Promise<boolean>
    onInnerModalChange?: (open: boolean) => void
}

function ProjectSection({
    project,
    collapsed,
    selectedSessionID,
    selectedProjectID,
    activeProjectID,
    closingSessionIds,
    deletingSessionIds,
    projectDeleting,
    projectUpdating,
    busy,
    actionsDisabled,
    onSelectSession,
    onSelectProject,
    onToggleProject,
    onOpenSession,
    onDeleteSession,
    onRenameSession,
    onRevealSessionFile,
    onInnerModalChange,
}: ProjectSectionProps) {
    const projectSessions = useSessionCatalog({
        mode: 'project',
        projectId: project.id,
        enabled: !collapsed,
    })

    const sessionListID = `project-sessions-${encodeURIComponent(project.id)}`
    const selected = project.id === selectedProjectID
    const hasActiveSession = project.id === activeProjectID
        || projectSessions.sessions.some((item) => item.id === selectedSessionID)
    const archived = project.state === 'archived'
    const projectMutating = projectDeleting || projectUpdating
    const newSessionDisabled = busy || actionsDisabled || archived || projectMutating
    const sectionState = `${archived ? ' is-archived' : ''}${projectMutating ? ' is-deleting' : ''}`
    const headingState = selected ? 'selected' : hasActiveSession ? 'has-active-session' : ''
    const countLabel = projectSessions.loaded
        ? `${projectSessions.sessions.length}${projectSessions.hasMore ? '+' : ''}`
        : ''

    return (
        <section className={`project-section proj${sectionState}`}>
            <div className={`project-heading proj-row ${headingState}`}>
                <button
                    className="project-toggle"
                    type="button"
                    title={`${collapsed ? '展开' : '折叠'} ${project.name} (${project.path})`}
                    aria-label={`${collapsed ? '展开' : '折叠'}项目 ${project.name}`}
                    aria-expanded={!collapsed}
                    aria-controls={sessionListID}
                    onClick={() => onToggleProject(project.id, !collapsed)}
                >
                    <span className={`project-chevron chev ${collapsed ? 'collapsed' : ''}`} aria-hidden="true">
                        <ChevronDown size={14} strokeWidth={2.2} />
                    </span>
                </button>
                <button
                    className="project-select"
                    type="button"
                    disabled={projectDeleting}
                    title={`${project.name} (${project.path})`}
                    aria-label={`打开项目概览 ${project.name}`}
                    onClick={() => onSelectProject(project)}
                >
                    <span className="project-heading-copy">
                        <strong className="name">
                            {project.name}
                            {archived && <span className="project-state-chip">已归档</span>}
                            {projectUpdating && <span className="project-state-chip">更新中</span>}
                            {projectDeleting && <span className="project-state-chip is-danger">删除中</span>}
                        </strong>
                        <small>{project.path}</small>
                    </span>
                </button>
                {countLabel && <span className="project-count count">{countLabel}</span>}
                <button
                    className="icon-button project-session-button"
                    type="button"
                    title={
                        projectDeleting
                            ? '项目正在删除中'
                            : projectUpdating
                                ? '项目正在更新中'
                                : archived
                                    ? '已归档项目不可新建会话'
                                    : `在 ${project.name} 中新建会话`
                    }
                    aria-label={`在 ${project.name} 中新建会话`}
                    onClick={() => onOpenSession(project)}
                    disabled={newSessionDisabled}
                >
                    <MessageSquarePlus size={15} strokeWidth={1.8} aria-hidden="true" />
                </button>
            </div>
            <div className="project-path" title={project.path}>{project.path}</div>
            <div className={`session-list ${collapsed ? 'collapsed' : ''}`} id={sessionListID} hidden={collapsed}>
                {projectSessions.loading && !projectSessions.loaded && (
                    <div className="project-sessions-status" role="status" aria-busy="true">
                        <LoaderCircle size={13} className="is-spinning" aria-hidden="true" />
                        <span>正在加载会话…</span>
                    </div>
                )}
                {projectSessions.error && (
                    <div className="project-sessions-error" role="alert">
                        <span>{projectSessions.error.message}</span>
                        <button
                            className="icon-button"
                            type="button"
                            title="重试加载会话"
                            aria-label={`重试加载项目 ${project.name} 的会话`}
                            onClick={() => { void projectSessions.refresh() }}
                        >
                            <RefreshCw size={12} strokeWidth={1.9} aria-hidden="true" />
                        </button>
                    </div>
                )}
                {projectSessions.loaded && !projectSessions.error && projectSessions.sessions.length === 0 && (
                    <div className="project-sessions-empty">暂无会话</div>
                )}
                {projectSessions.sessions.map((item) => {
                    const sessionTitle = item.title || '未命名会话'
                    const sessionClosing = closingSessionIds.has(item.id)
                    const sessionDeleting = deletingSessionIds.has(item.id)
                    const rowDisabled = projectMutating || sessionClosing || sessionDeleting
                    const rowTooltip = sessionClosing
                        ? '会话正在关闭中'
                        : sessionDeleting
                            ? '会话正在删除中'
                            : projectDeleting
                                ? '所属项目正在删除中'
                                : projectUpdating
                                    ? '所属项目正在更新中'
                                    : sessionTitle
                    return (
                        <div
                            className={sessionRowClasses(item.id === selectedSessionID, rowDisabled)}
                            key={item.id}
                        >
                            <button
                                className="session-row-select"
                                type="button"
                                disabled={rowDisabled}
                                title={rowTooltip}
                                onClick={() => onSelectSession(project.id, item.id, item.title)}
                            >
                                <span className="session-row-copy">
                                    <strong className="name">{sessionTitle}</strong>
                                </span>
                                <SessionStatus closing={sessionClosing} deleting={sessionDeleting} />
                            </button>
                            <SessionActions
                                title={item.title}
                                busy={busy || rowDisabled}
                                disabled={busy || actionsDisabled || collapsed || rowDisabled}
                                onDelete={() => onDeleteSession(project.id, item.id)}
                                onRename={(expectedTitle, nextTitle) =>
                                    onRenameSession(project.id, item.id, expectedTitle, nextTitle)
                                }
                                onRevealFile={() => onRevealSessionFile(project.id, item.id)}
                                onModalOpenChange={onInnerModalChange}
                            />
                        </div>
                    )
                })}
                {projectSessions.hasMore && (
                    <button
                        className="catalog-load-more is-nested"
                        type="button"
                        disabled={projectSessions.loadingMore}
                        onClick={() => { void projectSessions.loadMore() }}
                    >
                        {projectSessions.loadingMore && (
                            <LoaderCircle size={12} className="is-spinning" aria-hidden="true" />
                        )}
                        <span>{projectSessions.loadingMore ? '加载中…' : '加载更多会话'}</span>
                    </button>
                )}
            </div>
        </section>
    )
}
