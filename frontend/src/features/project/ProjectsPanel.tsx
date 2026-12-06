import {
    AlertTriangle,
    ArrowRight,
    ChevronDown,
    FolderPlus,
    MessageSquarePlus,
    PanelLeftClose,
    Search,
    X,
} from 'lucide-react'
import { AsyncStateView, type AsyncViewState } from '../../components/ui'
import { formatRpcFailure } from '../../api'
import { SessionActions } from './SessionActions'
import type { ProjectGroup, ProjectPanelProps } from './types'

/** 桌面侧栏与窄窗抽屉共用的项目/会话目录：含单项目损坏隔离提示、关键字/ID 搜索与 closing/deleting 禁点保护。 */
export function ProjectsPanel({
    projectGroups,
    invalidProjects,
    projectsLoading,
    projectsLoaded,
    projectsError,
    sessionsCount,
    selectedSessionID,
    selectedProjectID,
    activeProjectID,
    closingSessionIds,
    deletingProjectIds,
    lookupID,
    searchOpen,
    collapsedProjects,
    busy,
    actionsDisabled,
    onLookupChange,
    onLoadSession,
    onToggleSearch,
    onRetryCatalog,
    onOpenProject,
    onOpenSession,
    onSelectProject,
    onSelectSession,
    onToggleProject,
    onDeleteSession,
    onRenameSession,
    onRevealSessionFile,
    onCloseNavigation,
    onInnerModalChange,
}: ProjectPanelProps) {
    const query = searchOpen ? lookupID.trim() : ''
    const listState: AsyncViewState = !projectsLoaded && projectsLoading
        ? {
            status: 'loading',
            label: '正在加载项目目录',
        }
        : projectsError && projectGroups.length === 0 && invalidProjects.length === 0
            ? {
                status: 'error',
                title: '加载项目目录失败',
                error: projectsError,
                onRetry: onRetryCatalog,
                retryLabel: '重试加载',
            }
            : projectGroups.length === 0 && invalidProjects.length === 0 && sessionsCount === 0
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

    return (
        <aside className="sidebar side projects-panel" id="workspace-navigation" aria-labelledby="workspace-navigation-title">
            <div className="sidebar-heading side-head">
                <span className="section-label" id="workspace-navigation-title">项目</span>
                <div className="sidebar-tools tools">
                    <span className="sidebar-count">{projectGroups.length}</span>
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
                        title="筛选项目或按会话 ID 打开"
                        aria-label={searchOpen ? '关闭项目与会话搜索' : '搜索项目或会话'}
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
                    <label htmlFor="session-id">筛选项目 / 会话，或输入会话 ID 直达</label>
                    <div className="lookup-row">
                        <div className="lookup-input-wrap">
                            <input
                                id="session-id"
                                value={lookupID}
                                onChange={(event) => onLookupChange(event.target.value)}
                                placeholder="名称、路径或会话 ID"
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
                            title="按 ID 打开会话"
                            aria-label="按 ID 打开会话"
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
                            <strong>发现 {invalidProjects.length} 个损坏的项目配置</strong>
                        </div>
                        <ul className="invalid-projects-list">
                            {invalidProjects.map((item, index) => (
                                <li key={`${item.path}-${index}`}>
                                    <code>{item.path}</code>
                                    <span>{formatRpcFailure(item.error)}</span>
                                </li>
                            ))}
                        </ul>
                    </section>
                )}

                <AsyncStateView state={listState} compact>
                    <div className="project-list">
                        {projectGroups.map((project) => (
                            <ProjectSection
                                key={project.id}
                                project={project}
                                collapsed={!query && collapsedProjects[project.id] === true}
                                selectedSessionID={selectedSessionID}
                                selectedProjectID={selectedProjectID}
                                activeProjectID={activeProjectID}
                                closingSessionIds={closingSessionIds}
                                projectDeleting={deletingProjectIds.has(project.id)}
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
                    {query && projectGroups.length === 0 && (
                        <p className="muted-copy">没有匹配的项目或会话，可点击右侧箭头尝试按会话 ID 直达。</p>
                    )}
                </AsyncStateView>
            </div>
        </aside>
    )
}

type ProjectSectionProps = {
    project: ProjectGroup
    collapsed: boolean
    selectedSessionID: string
    selectedProjectID: string
    activeProjectID: string
    closingSessionIds: ReadonlySet<string>
    projectDeleting: boolean
    busy: boolean
    actionsDisabled: boolean
    onSelectSession: (id: string) => void
    onSelectProject: (project: ProjectGroup) => void
    onToggleProject: (id: string) => void
    onOpenSession: (project: ProjectGroup) => void
    onDeleteSession: (projectId: string, sessionId: string) => Promise<boolean>
    onRenameSession: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealSessionFile: (sessionId: string) => Promise<boolean>
    onInnerModalChange?: (open: boolean) => void
}

function ProjectSection({
    project,
    collapsed,
    selectedSessionID,
    selectedProjectID,
    activeProjectID,
    closingSessionIds,
    projectDeleting,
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
    const sessionListID = `project-sessions-${encodeURIComponent(project.id)}`
    const selected = project.id === selectedProjectID
    const hasActiveSession = project.id === activeProjectID || project.sessions.some((item) => item.id === selectedSessionID)
    const archived = project.state === 'archived'
    const newSessionDisabled = busy || actionsDisabled || archived || projectDeleting

    return (
        <section className={`project-section proj${archived ? ' is-archived' : ''}${projectDeleting ? ' is-deleting' : ''}`}>
            <div className={`project-heading proj-row ${selected ? 'selected' : hasActiveSession ? 'has-active-session' : ''}`}>
                <button
                    className="project-toggle"
                    type="button"
                    title={`${collapsed ? '展开' : '折叠'} ${project.name} (${project.path})`}
                    aria-label={`${collapsed ? '展开' : '折叠'}项目 ${project.name}`}
                    aria-expanded={!collapsed}
                    aria-controls={sessionListID}
                    onClick={() => onToggleProject(project.id)}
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
                            {projectDeleting && <span className="project-state-chip is-danger">删除中</span>}
                        </strong>
                        <small>{project.path}</small>
                    </span>
                </button>
                <span className="project-count count">{project.sessions.length}</span>
                <button
                    className="icon-button project-session-button"
                    type="button"
                    title={
                        projectDeleting
                            ? '项目正在删除中'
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
                {project.sessions.map((item) => {
                    const sessionTitle = item.title || '未命名会话'
                    const sessionClosing = closingSessionIds.has(item.id)
                    const rowDisabled = projectDeleting || sessionClosing
                    return (
                        <div className={`session-row sess ${item.id === selectedSessionID ? 'selected' : ''}${rowDisabled ? ' is-disabled' : ''}`} key={item.id}>
                            <button
                                className="session-row-select"
                                type="button"
                                disabled={rowDisabled}
                                title={rowDisabled ? (projectDeleting ? '所属项目正在删除中' : '会话正在关闭中') : sessionTitle}
                                onClick={() => onSelectSession(item.id)}
                            >
                                <span className="session-row-copy">
                                    <strong className="name">{sessionTitle}</strong>
                                </span>
                            </button>
                            <SessionActions
                                title={item.title}
                                busy={busy || rowDisabled}
                                disabled={busy || actionsDisabled || collapsed || rowDisabled}
                                onDelete={() => onDeleteSession(project.id, item.id)}
                                onRename={(expectedTitle, nextTitle) => onRenameSession(project.id, item.id, expectedTitle, nextTitle)}
                                onRevealFile={() => onRevealSessionFile(item.id)}
                                onModalOpenChange={onInnerModalChange}
                            />
                        </div>
                    )
                })}
            </div>
        </section>
    )
}
