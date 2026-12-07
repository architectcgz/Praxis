import { useCallback, useEffect, useEffectEvent, useMemo, useState, type SubmitEvent } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, CircleAlert, FolderOpen, Layers, LoaderCircle, RefreshCw, X } from 'lucide-react'
import { ConfirmDialog, Drawer, ErrorBoundary, RenderFallback } from '../../components/ui'
import type { AppError } from '../../api'
import { EditProjectDialog } from '../project/EditProjectDialog'
import { NewProjectDialog } from '../project/NewProjectDialog'
import { ProjectOverview } from '../project/ProjectOverview'
import { ProjectsPanel } from '../project/ProjectsPanel'
import { buildProjectGroups } from '../project/projectGroups'
import type { ProjectGroup } from '../project/types'
import { SessionPanel } from '../session/SessionPanel'
import { SessionWorkspace, type SessionPageControls } from './SessionWorkspace'
import { useProjectWorkspace } from './useProjectWorkspace'
import { WorkspaceHeader, type WorkspaceSessionTab } from './WorkspaceHeader'
import { WorkspaceRail } from './WorkspaceRail'

function setRecordEntry<T>(record: Record<string, T>, key: string, value: T): Record<string, T> {
    const next: Record<string, T> = Object.assign({}, record)
    next[key] = value
    return next
}

function deleteRecordEntry<T>(record: Record<string, T>, key: string): Record<string, T> {
    const next: Record<string, T> = Object.assign({}, record)
    delete next[key]
    return next
}

export function ProjectWorkspace() {
    const workspace = useProjectWorkspace()
    const { data } = workspace
    const { projectCatalog, sessionCatalog } = data
    const [lookupID, setLookupID] = useState('')
    const [searchOpen, setSearchOpen] = useState(false)
    const [newProjectOpen, setNewProjectOpen] = useState(false)
    const [editingProject, setEditingProject] = useState<ProjectGroup | null>(null)
    const [confirmCloseSessionId, setConfirmCloseSessionId] = useState('')
    const [confirmDeleteProject, setConfirmDeleteProject] = useState<ProjectGroup | null>(null)
    const [collapsedProjects, setCollapsedProjects] = useState<Record<string, boolean>>({})
    const [pageControls, setPageControls] = useState<Record<string, SessionPageControls>>({})

    const allProjectGroups = useMemo(
        () => buildProjectGroups(projectCatalog.projects, sessionCatalog.sessions, ''),
        [projectCatalog.projects, sessionCatalog.sessions],
    )
    const filteredProjectGroups = useMemo(
        () => buildProjectGroups(projectCatalog.projects, sessionCatalog.sessions, searchOpen ? lookupID : ''),
        [projectCatalog.projects, sessionCatalog.sessions, searchOpen, lookupID],
    )

    const sessionProjectMap = useMemo(() => {
        const map = new Map<string, { projectId: string; projectName: string }>()
        for (const group of allProjectGroups) {
            for (const session of group.sessions) {
                map.set(session.id, { projectId: group.id, projectName: group.name })
            }
        }
        return map
    }, [allProjectGroups])

    const activePage = pageControls[workspace.activeSessionId]
    const activeProject = workspace.activeView === 'project'
        ? allProjectGroups.find((item) => item.id === workspace.selectedProjectId)
        : allProjectGroups.find((item) => item.sessions.some((session) => session.id === workspace.activeSessionId))

    const sessionTabs: WorkspaceSessionTab[] = useMemo(() => workspace.openSessionIds.map((id) => {
        const controls = pageControls[id]
        const catalogSession = sessionCatalog.sessions.find((item) => item.id === id)
        const title = controls?.title || catalogSession?.title || '未命名会话'
        const projectId = controls?.projectID || catalogSession?.projectId || ''
        const closing = workspace.closingSessionIds.has(id)
        const projectDeleting = Boolean(projectId && projectCatalog.deletingProjectIds.has(projectId))
        return {
            id,
            title,
            status: controls?.status || 'idle',
            closing,
            disabled: closing || projectDeleting,
        }
    }), [
        workspace.openSessionIds,
        sessionCatalog.sessions,
        workspace.closingSessionIds,
        projectCatalog.deletingProjectIds,
        pageControls,
    ])

    const onPageState = useCallback((id: string, controls: SessionPageControls) => {
        setPageControls((current) => setRecordEntry(current, id, controls))
    }, [])

    const handleGlobalKeyDown = useEffectEvent((event: KeyboardEvent) => {
        if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
            event.preventDefault()
            workspace.toggleNavigation()
        }
    })

    useEffect(() => {
        window.addEventListener('keydown', handleGlobalKeyDown)
        return () => window.removeEventListener('keydown', handleGlobalKeyDown)
    }, [])

    const selectProject = (project: ProjectGroup) => {
        workspace.clearError()
        workspace.setSelectedProjectId(project.id)
        workspace.setActiveView('project')
        setCollapsedProjects((current) => (current[project.id] ? setRecordEntry(current, project.id, false) : current))
        if (workspace.isNarrow) workspace.setDrawerOpen(false)
    }

    const handleCreateSession = (project: ProjectGroup) => {
        if (project.state === 'archived' || projectCatalog.deletingProjectIds.has(project.id)) return
        workspace.clearError()
        workspace.setSelectedProjectId(project.id)
        void workspace.createNewSession(project.id)
    }

    const handleLookupSubmit = (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const trimmed = lookupID.trim()
        if (!trimmed) return
        workspace.openOrActivateSession(trimmed)
        setSearchOpen(false)
    }

    const confirmCloseSession = async () => {
        const id = confirmCloseSessionId
        if (!id || workspace.closingSessionIds.has(id)) return
        const controls = pageControls[id]
        workspace.markSessionClosing(id, true)
        try {
            if (controls) {
                const closed = await controls.close()
                if (!closed) {
                    workspace.openOrActivateSession(id)
                    setConfirmCloseSessionId('')
                    return
                }
            }
            workspace.unloadSessions(new Set([id]))
            setPageControls((current) => deleteRecordEntry(current, id))
            setConfirmCloseSessionId('')
        } finally {
            workspace.markSessionClosing(id, false)
        }
    }

    const confirmDeleteProjectAction = async () => {
        const target = confirmDeleteProject
        if (!target || projectCatalog.deletingProjectIds.has(target.id)) return
        const removed = await workspace.deleteProjectCascade(target.id)
        if (removed) {
            setConfirmDeleteProject(null)
        }
    }

    if (data.initialLoading) {
        return (
            <main className="workspace-loading" role="status" aria-busy="true">
                <LoaderCircle size={20} className="is-spinning" aria-hidden="true" />
                <span>正在加载 Praxis 工作区</span>
            </main>
        )
    }

    const hasTabs = workspace.openSessionIds.length > 0
    const selectedProject = allProjectGroups.find((item) => item.id === workspace.selectedProjectId)
    const closingTargetControls = confirmCloseSessionId ? pageControls[confirmCloseSessionId] : undefined
    const closingTargetBusy = Boolean(confirmCloseSessionId && workspace.closingSessionIds.has(confirmCloseSessionId))
    const deletingTargetBusy = Boolean(confirmDeleteProject && projectCatalog.deletingProjectIds.has(confirmDeleteProject.id))
    const bannerHost = document.getElementById('root') ?? document.body

    const projectsPanelNode = (
        <ProjectsPanel
            projectGroups={filteredProjectGroups}
            invalidProjects={projectCatalog.invalidProjects}
            projectsLoading={projectCatalog.loading}
            projectsLoaded={projectCatalog.loaded}
            projectsError={projectCatalog.error}
            sessionsCount={sessionCatalog.sessions.length}
            selectedSessionID={workspace.activeView === 'session' ? workspace.activeSessionId : ''}
            selectedProjectID={workspace.activeView === 'project' ? workspace.selectedProjectId : ''}
            activeProjectID={workspace.activeView === 'session' ? (activeProject?.id ?? '') : ''}
            closingSessionIds={workspace.closingSessionIds}
            deletingProjectIds={projectCatalog.deletingProjectIds}
            lookupID={lookupID}
            searchOpen={searchOpen}
            collapsedProjects={collapsedProjects}
            busy={workspace.busy}
            actionsDisabled={Boolean(data.startupError)}
            onLookupChange={setLookupID}
            onLoadSession={handleLookupSubmit}
            onToggleSearch={() => setSearchOpen((open) => !open)}
            onRetryCatalog={() => void data.refreshCatalog()}
            onOpenProject={() => { workspace.clearError(); setNewProjectOpen(true) }}
            onEditProject={(project) => setEditingProject(project)}
            onRequestDeleteProject={(project) => setConfirmDeleteProject(project)}
            onOpenSession={handleCreateSession}
            onDeleteSession={workspace.deleteSession}
            onRenameSession={workspace.renameSession}
            onRevealSessionFile={workspace.revealSessionLog}
            onSelectProject={selectProject}
            onSelectSession={workspace.openOrActivateSession}
            onToggleProject={(id) => setCollapsedProjects((current) => setRecordEntry(current, id, !current[id]))}
            onCloseNavigation={workspace.closeNavigation}
            onInnerModalChange={workspace.isNarrow ? workspace.setDrawerInnerModalOpen : undefined}
        />
    )

    return (
        <div className={`app-shell${!workspace.isNarrow && workspace.navigationOpen ? ' is-sidebar-open' : ''}`}>
            <WorkspaceRail
                navigationOpen={workspace.navigationOpen}
                canCreateProject={!data.startupError}
                onToggleNavigation={workspace.toggleNavigation}
                onOpenNewProject={() => { workspace.clearError(); setNewProjectOpen(true) }}
            />

            {!workspace.isNarrow && workspace.navigationOpen && (
                <div className="workspace-sidebar-pane">
                    {projectsPanelNode}
                </div>
            )}

            {workspace.isNarrow && workspace.drawerOpen && (
                <Drawer
                    labelledBy="workspace-navigation-title"
                    onClose={() => workspace.setDrawerOpen(false)}
                >
                    {projectsPanelNode}
                </Drawer>
            )}

            <div className="workspace-main">
                <WorkspaceHeader
                    activeView={workspace.activeView}
                    selectedSessionID={workspace.activeSessionId}
                    tabs={sessionTabs}
                    projectName={activeProject?.name}
                    isNarrow={workspace.isNarrow}
                    navigationOpen={workspace.navigationOpen}
                    busy={workspace.busy || Boolean(activePage?.busy)}
                    refreshing={data.refreshing}
                    canRefresh={!data.startupError}
                    subagentSummary={workspace.activeView === 'session' ? activePage?.subagentSummary : undefined}
                    onSelectSession={workspace.openOrActivateSession}
                    onRequestCloseSession={(id) => {
                        if (!workspace.closingSessionIds.has(id)) setConfirmCloseSessionId(id)
                    }}
                    onToggleNavigation={workspace.toggleNavigation}
                    onRefreshCatalog={() => void data.refreshCatalog()}
                    onOpenOverview={workspace.activeView === 'session' ? activePage?.openOverview : undefined}
                />

                <div className="workspace-stage-body">
                    {data.startupError ? (
                        <div className="workbench-sheets">
                            <main className="main-panel workbench-sheet">
                                <StartupFailureGuide
                                    error={data.startupError}
                                    onRetry={() => {
                                        void data.retryRuntimeCatalog()
                                        void data.refreshCatalog()
                                    }}
                                />
                            </main>
                        </div>
                    ) : (
                        <>
                            {workspace.openSessionIds.map((id) => {
                                const meta = sessionProjectMap.get(id)
                                const projectId = meta?.projectId ?? pageControls[id]?.projectID ?? ''
                                const sessionActive = workspace.activeView === 'session' && workspace.activeSessionId === id
                                const sessionDisabled = workspace.closingSessionIds.has(id)
                                    || Boolean(projectId && projectCatalog.deletingProjectIds.has(projectId))
                                return (
                                    <ErrorBoundary
                                        key={id}
                                        resetKeys={[id]}
                                        onError={(error, info) => {
                                            console.error('会话页签渲染失败。', { sessionId: id }, error, info)
                                        }}
                                        fallback={({ reset }) => (
                                            <div className="session-workspace" hidden={!sessionActive}>
                                                <div className="workbench-sheets">
                                                    <main className="main-panel workbench-sheet">
                                                        <RenderFallback
                                                            title="当前会话显示异常"
                                                            description="该会话视图发生意外的界面渲染异常，其他已打开的会话不受影响。你可以先重试，或关闭此页签后再重新打开。"
                                                            onRetry={reset}
                                                            extraActions={(
                                                                <button
                                                                    className="quiet-button"
                                                                    type="button"
                                                                    disabled={sessionDisabled}
                                                                    onClick={() => {
                                                                        if (!workspace.closingSessionIds.has(id)) {
                                                                            setConfirmCloseSessionId(id)
                                                                        }
                                                                    }}
                                                                >
                                                                    <span>关闭页签</span>
                                                                </button>
                                                            )}
                                                        />
                                                    </main>
                                                </div>
                                            </div>
                                        )}
                                    >
                                        <SessionWorkspace
                                            sessionID={id}
                                            projectID={projectId}
                                            title={sessionCatalog.sessions.find((item) => item.id === id)?.title}
                                            projectName={meta?.projectName}
                                            catalog={data.catalog}
                                            active={sessionActive}
                                            disabled={sessionDisabled}
                                            sessionsCount={sessionCatalog.sessions.length}
                                            projectsCount={allProjectGroups.length}
                                            onOpenProject={() => { workspace.clearError(); setNewProjectOpen(true) }}
                                            createNewSession={workspace.createNewSession}
                                            onStateChange={onPageState}
                                        />
                                    </ErrorBoundary>
                                )
                            })}

                            {(workspace.activeView !== 'session' || !hasTabs) && (
                                <div className="workbench-sheets">
                                    <main className="main-panel workbench-sheet">
                                        {workspace.activeView === 'project' && selectedProject ? (
                                            <>
                                                <div className="workbench-sheet-head">
                                                    <div className="workbench-sheet-head-left">
                                                        <FolderOpen size={15} strokeWidth={1.85} aria-hidden="true" />
                                                        <strong className="workbench-sheet-title">{selectedProject.name}</strong>
                                                        <span className="workbench-sheet-subtitle">项目概览</span>
                                                    </div>
                                                    <div className="workbench-sheet-head-right">
                                                        <span className="workbench-sheet-meta">{selectedProject.sessions.length} 个会话</span>
                                                    </div>
                                                </div>
                                                <ProjectOverview
                                                    project={selectedProject}
                                                    selectedSessionID={workspace.activeSessionId}
                                                    openedSessionIDs={workspace.openSessionIds}
                                                    closingSessionIds={workspace.closingSessionIds}
                                                    deleting={projectCatalog.deletingProjectIds.has(selectedProject.id)}
                                                    busy={workspace.busy}
                                                    onSelectSession={workspace.openOrActivateSession}
                                                    onOpenSession={handleCreateSession}
                                                    onEditProject={(project) => setEditingProject(project)}
                                                    onRequestDeleteProject={(project) => setConfirmDeleteProject(project)}
                                                />
                                            </>
                                        ) : (
                                            <>
                                                <div className="workbench-sheet-head">
                                                    <div className="workbench-sheet-head-left">
                                                        <Layers size={15} strokeWidth={1.85} aria-hidden="true" />
                                                        <strong className="workbench-sheet-title">工作台</strong>
                                                        <span className="workbench-sheet-subtitle">本地多 Agent 协作工作区</span>
                                                    </div>
                                                    <div className="workbench-sheet-head-right">
                                                        <span className="workbench-sheet-meta">
                                                            {allProjectGroups.length} 个项目 · {sessionCatalog.sessions.length} 个会话
                                                        </span>
                                                    </div>
                                                </div>
                                                {data.catalog && data.catalog.providers.length === 0 && (
                                                    <div className="empty-catalog-notice" role="status">
                                                        尚未在 <code>.praxis/config/models.json</code> 与 <code>auth.json</code> 中配置可用模型，请在本地补全模型与凭据后重启 Praxis。
                                                    </div>
                                                )}
                                                <SessionPanel
                                                    loading={false}
                                                    hasSession={false}
                                                    sessionsCount={sessionCatalog.sessions.length}
                                                    projectsCount={allProjectGroups.length}
                                                    onOpenProject={() => { workspace.clearError(); setNewProjectOpen(true) }}
                                                />
                                            </>
                                        )}
                                    </main>
                                </div>
                            )}
                        </>
                    )}
                </div>
            </div>

            {workspace.errorMessage && createPortal(
                <div className="error-banner" role="alert" aria-atomic="true">
                    <span className="error-banner-message">
                        <CircleAlert size={18} aria-hidden="true" />
                        <span>{workspace.errorMessage}</span>
                    </span>
                    <button
                        className="icon-button error-banner-close"
                        type="button"
                        title="关闭提示"
                        aria-label="关闭错误提示"
                        onClick={workspace.clearError}
                    >
                        <X size={15} strokeWidth={1.8} aria-hidden="true" />
                    </button>
                </div>,
                bannerHost,
            )}

            {newProjectOpen && (
                <NewProjectDialog
                    onCreated={(project) => {
                        void data.refreshCatalog()
                        workspace.setSelectedProjectId(project.id)
                        workspace.setActiveView('project')
                    }}
                    onClose={() => setNewProjectOpen(false)}
                />
            )}

            {editingProject && (
                <EditProjectDialog
                    project={editingProject}
                    onSave={async (projectId, req) => {
                        const updated = await projectCatalog.editProject(projectId, req)
                        void data.refreshCatalog()
                        return updated
                    }}
                    onClose={() => setEditingProject(null)}
                />
            )}

            {confirmCloseSessionId && (
                <ConfirmDialog
                    category="会话操作"
                    title="关闭会话页签？"
                    closeLabel="关闭确认对话框"
                    confirmLabel={closingTargetBusy ? '正在关闭…' : closingTargetControls?.activeRun ? '停止任务并关闭' : '确认关闭'}
                    danger
                    busy={closingTargetBusy}
                    onConfirm={() => void confirmCloseSession()}
                    onClose={() => setConfirmCloseSessionId('')}
                >
                    <p>
                        {closingTargetControls?.activeRun
                            ? '该会话当前有正在运行的主/子代理任务。确认关闭将立即停止本会话内的全部任务，未发送草稿将丢失，但已落盘的历史记录仍完整保留，后续可随时重新打开。'
                            : '确认关闭该会话页签吗？未发送的草稿会丢失，已保存的历史记录会完整保留，不影响其他打开的会话。'}
                    </p>
                </ConfirmDialog>
            )}

            {confirmDeleteProject && (
                <ConfirmDialog
                    category="项目管理"
                    title={`删除项目“${confirmDeleteProject.name}”？`}
                    closeLabel="关闭删除项目确认对话框"
                    confirmLabel={deletingTargetBusy ? '正在停运并删除…' : '确认删除项目'}
                    danger
                    busy={deletingTargetBusy}
                    onConfirm={() => void confirmDeleteProjectAction()}
                    onClose={() => setConfirmDeleteProject(null)}
                >
                    <p>
                        此操作将立即停止该项目下所有运行中的主/子代理任务，并永久删除该项目的全部会话元数据与历史日志文件（共 {confirmDeleteProject.sessions.length} 个会话）。
                    </p>
                    <p className="delete-project-safety-note">
                        安全承诺：删除项目<strong>绝不会修改或删除</strong>您的本机代码目录 <code>{confirmDeleteProject.path}</code>。
                    </p>
                </ConfirmDialog>
            )}
        </div>
    )
}

function StartupFailureGuide({ error, onRetry }: { error: AppError; onRetry: () => void }) {
    const path = typeof error.params?.path === 'string' ? error.params.path : ''
    const field = typeof error.params?.field === 'string' ? error.params.field : ''
    const reason = typeof error.params?.reason === 'string' ? error.params.reason : ''

    return (
        <div className="scroll-region">
            <section className="page startup-failure-guide" role="alert" aria-labelledby="startup-failure-title">
                <div className="startup-failure-head">
                    <AlertTriangle size={22} strokeWidth={1.8} aria-hidden="true" />
                    <div>
                        <span className="section-label">启动期配置检查失败</span>
                        <h1 id="startup-failure-title">本地配置需要修复后重启</h1>
                    </div>
                </div>
                <p className="startup-failure-message">{error.message}</p>
                {(path || field || reason) && (
                    <dl className="startup-failure-details">
                        {path && <div><dt>涉及文件</dt><dd><code>{path}</code></dd></div>}
                        {field && <div><dt>涉及字段</dt><dd><code>{field}</code></dd></div>}
                        {reason && <div><dt>原因标识</dt><dd><code>{reason}</code></dd></div>}
                        <div><dt>错误码</dt><dd><code>{error.code}</code></dd></div>
                    </dl>
                )}
                <p className="startup-failure-hint">
                    Praxis 将本地 <code>.praxis/config/</code> 配置文件作为唯一真相源（不在界面内编辑配置）。请依据上述定位修正配置文件并重启应用，完整底层诊断日志位于 <code>.praxis/praxis.log</code>。
                </p>
                <div className="startup-failure-actions">
                    <button className="quiet-button" type="button" onClick={onRetry}>
                        <RefreshCw size={14} strokeWidth={1.9} aria-hidden="true" />
                        <span>重新检测状态</span>
                    </button>
                </div>
            </section>
        </div>
    )
}
