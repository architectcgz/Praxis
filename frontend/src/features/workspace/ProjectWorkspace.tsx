import {
    useCallback,
    useEffect,
    useEffectEvent,
    useMemo,
    useState,
    type SubmitEvent,
} from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, CircleAlert, FolderOpen, Layers, LoaderCircle, X } from 'lucide-react'
import {
    AsyncStateView,
    ConfirmDialog,
    Drawer,
    ErrorBoundary,
    ModalDialog,
    RenderFallback,
    type AsyncViewState,
} from '../../components/ui'
import type { AppError, Project } from '../../api'
import { hasErrorCode } from '../../shared/errors'
import { EditProjectDialog } from '../project/EditProjectDialog'
import { NewProjectDialog } from '../project/NewProjectDialog'
import { ProjectOverview } from '../project/ProjectOverview'
import { ProjectsPanel } from '../project/ProjectsPanel'
import { useProjectDetail } from '../project/useProjectData'
import { SessionPanel } from '../session/SessionPanel'
import { useSessionCatalog } from '../session/useSessionCatalog'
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
    const { projectCatalog, recentSessions } = data

    const [lookupID, setLookupID] = useState('')
    const [searchOpen, setSearchOpen] = useState(false)
    const [archivedOpen, setArchivedOpen] = useState(false)
    const [newProjectOpen, setNewProjectOpen] = useState(false)
    const [editingProject, setEditingProject] = useState<Project | null>(null)
    const [confirmCloseSessionId, setConfirmCloseSessionId] = useState('')
    const [confirmDeleteProject, setConfirmDeleteProject] = useState<Project | null>(null)
    const [collapsedProjects, setCollapsedProjects] = useState<Record<string, boolean>>({})
    const [pageControls, setPageControls] = useState<Record<string, SessionPageControls>>({})

    const searchQuery = searchOpen ? lookupID.trim() : ''
    const searchCatalog = useSessionCatalog({
        mode: 'search',
        query: searchQuery,
        enabled: Boolean(searchQuery),
    })

    const selectedProjectDetail = useProjectDetail(
        workspace.selectedProjectId,
        workspace.activeView === 'project' && Boolean(workspace.selectedProjectId),
    )

    const selectedProject: Project | null = workspace.selectedProjectId
        ? (selectedProjectDetail.project ?? data.projectsById.get(workspace.selectedProjectId) ?? null)
        : null

    const overviewSessions = useSessionCatalog({
        mode: 'project',
        projectId: selectedProject?.id ?? '',
        enabled: workspace.activeView === 'project' && Boolean(selectedProject?.id),
    })

    const overviewCount = overviewSessions.loaded
        ? `${overviewSessions.sessions.length}${overviewSessions.hasMore ? '+' : ''} 个会话`
        : overviewSessions.error ? '会话加载失败' : '加载会话中…'
    const projectCount = `${projectCatalog.projects.length}${projectCatalog.hasMore ? '+' : ''}`
    const sessionCount = `${recentSessions.sessions.length}${recentSessions.hasMore ? '+' : ''}`
    const projectId = workspace.selectedProjectId

    const recentTitlesById = useMemo(() => {
        const map = new Map<string, string>()
        for (const item of recentSessions.sessions) {
            map.set(item.id, item.title)
        }
        return map
    }, [recentSessions.sessions])

    const activeTab = useMemo(
        () => workspace.openSessions.find((tab) => tab.sessionId === workspace.activeSessionId),
        [workspace.openSessions, workspace.activeSessionId],
    )
    const activePage = pageControls[workspace.activeSessionId]
    const activeProject = workspace.activeView === 'project'
        ? selectedProject
        : (activeTab ? (data.projectsById.get(activeTab.projectId) ?? null) : null)

    const sessionTabs: WorkspaceSessionTab[] = useMemo(() => workspace.openSessions.map((tab) => {
        const controls = pageControls[tab.sessionId]
        const baseTitle = controls?.title || tab.title || recentTitlesById.get(tab.sessionId) || '未命名会话'
        const closing = workspace.closingSessionIds.has(tab.sessionId)
        const deleting = workspace.deletingSessionIds.has(tab.sessionId)
        const projectBusy = projectCatalog.deletingProjectIds.has(tab.projectId)
            || projectCatalog.updatingProjectIds.has(tab.projectId)
        return {
            id: tab.sessionId,
            title: deleting ? `${baseTitle}（正在删除…）` : baseTitle,
            status: controls?.status || 'idle',
            closing,
            disabled: closing || deleting || projectBusy,
        }
    }), [
        workspace.openSessions,
        workspace.closingSessionIds,
        workspace.deletingSessionIds,
        projectCatalog.deletingProjectIds,
        projectCatalog.updatingProjectIds,
        pageControls,
        recentTitlesById,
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

    const selectProject = (project: Project) => {
        workspace.clearError()
        workspace.setSelectedProjectId(project.id)
        workspace.setActiveView('project')
        if (project.state === 'archived') {
            setArchivedOpen(true)
        }
        setCollapsedProjects((current) => setRecordEntry(current, project.id, false))
        if (workspace.isNarrow) workspace.setDrawerOpen(false)
    }

    const handleCreateSession = (project: Project) => {
        if (
            project.state === 'archived'
            || projectCatalog.deletingProjectIds.has(project.id)
            || projectCatalog.updatingProjectIds.has(project.id)
        ) {
            return
        }
        workspace.clearError()
        workspace.setSelectedProjectId(project.id)
        void workspace.createNewSession(project.id)
    }

    const handleSelectTab = (sessionId: string) => {
        const tab = workspace.openSessions.find((item) => item.sessionId === sessionId)
        if (!tab) return
        workspace.openOrActivateSession(tab.projectId, tab.sessionId, tab.title)
    }

    const handleDeleteSession = async (projectId: string, sessionId: string): Promise<boolean> => {
        const ok = await workspace.deleteSession(projectId, sessionId)
        if (ok) {
            setPageControls((current) => deleteRecordEntry(current, sessionId))
            if (confirmCloseSessionId === sessionId) {
                setConfirmCloseSessionId('')
            }
        }
        return ok
    }

    const handleLookupSubmit = (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const trimmed = lookupID.trim()
        if (!trimmed) return
        const exactMatch = searchCatalog.sessions.find((item) => item.id === trimmed)
            ?? recentSessions.sessions.find((item) => item.id === trimmed)
        if (!exactMatch) return
        workspace.openOrActivateSession(exactMatch.projectId, exactMatch.id, exactMatch.title)
        setSearchOpen(false)
    }

    const confirmCloseSession = async () => {
        const id = confirmCloseSessionId
        const tab = workspace.openSessions.find((item) => item.sessionId === id)
        if (!tab || workspace.closingSessionIds.has(id) || workspace.deletingSessionIds.has(id)) return
        const controls = pageControls[id]
        workspace.markSessionClosing(id, true)
        let closed = false
        try {
            closed = controls
                ? await controls.close()
                : await workspace.closeSessionFallback(tab.projectId, tab.sessionId)
        } finally {
            workspace.markSessionClosing(id, false)
        }
        if (!closed) {
            if (controls) {
                workspace.openOrActivateSession(tab.projectId, tab.sessionId, tab.title)
            }
            setConfirmCloseSessionId('')
            return
        }
        workspace.unloadSession(id)
        setPageControls((current) => deleteRecordEntry(current, id))
        setConfirmCloseSessionId('')
    }

    const confirmDeleteProjectAction = async () => {
        const target = confirmDeleteProject
        if (!target || projectCatalog.deletingProjectIds.has(target.id)) return
        if (workspace.countProjectOpenTabs(target.id) > 0) return
        await workspace.deleteProject(target.id)
        setConfirmDeleteProject(null)
    }

    if (data.initialLoading) {
        return (
            <main className="workspace-loading" role="status" aria-busy="true">
                <LoaderCircle size={20} className="is-spinning" aria-hidden="true" />
                <span>正在加载 Praxis 工作区</span>
            </main>
        )
    }

    const hasTabs = workspace.openSessions.length > 0
    const closingTargetControls = confirmCloseSessionId ? pageControls[confirmCloseSessionId] : undefined
    const closingTargetBusy = Boolean(
        confirmCloseSessionId && workspace.closingSessionIds.has(confirmCloseSessionId),
    )
    const deletingTargetBusy = Boolean(
        confirmDeleteProject && projectCatalog.deletingProjectIds.has(confirmDeleteProject.id),
    )
    const deleteProjectOpenTabs = confirmDeleteProject
        ? workspace.countProjectOpenTabs(confirmDeleteProject.id)
        : 0
    const bannerHost = document.getElementById('root') ?? document.body

    const overviewProjectState: AsyncViewState = workspace.activeView === 'project'
        && workspace.selectedProjectId
        && !selectedProject
        ? (selectedProjectDetail.loading
            ? { status: 'loading', label: '正在加载项目详情' }
            : selectedProjectDetail.error
                ? {
                    status: 'error',
                    title: '加载项目详情失败',
                    error: selectedProjectDetail.error,
                    onRetry: () => { void selectedProjectDetail.refetch() },
                    retryLabel: '重试加载',
                }
                : { status: 'empty', content: <p className="muted-copy">未找到该项目或已被删除。</p> })
        : { status: 'ready' }

    const projectsPanelNode = (
        <ProjectsPanel
            projects={projectCatalog.projects}
            projectsById={data.projectsById}
            invalidProjects={projectCatalog.invalidProjects}
            projectsLoading={projectCatalog.loading}
            projectsLoaded={projectCatalog.loaded}
            projectsHasMore={projectCatalog.hasMore}
            projectsLoadingMore={projectCatalog.loadingMore}
            projectsError={projectCatalog.error}
            sessionsCount={recentSessions.sessions.length}
            selectedSessionID={workspace.activeView === 'session' ? workspace.activeSessionId : ''}
            selectedProjectID={workspace.activeView === 'project' ? workspace.selectedProjectId : ''}
            activeProjectID={workspace.activeView === 'session' ? (activeProject?.id ?? '') : ''}
            closingSessionIds={workspace.closingSessionIds}
            deletingSessionIds={workspace.deletingSessionIds}
            deletingProjectIds={projectCatalog.deletingProjectIds}
            updatingProjectIds={projectCatalog.updatingProjectIds}
            lookupID={lookupID}
            searchOpen={searchOpen}
            searchSessions={searchCatalog.sessions}
            searchLoading={searchCatalog.loading}
            searchLoaded={searchCatalog.loaded}
            searchHasMore={searchCatalog.hasMore}
            searchLoadingMore={searchCatalog.loadingMore}
            searchError={searchCatalog.error}
            collapsedProjects={collapsedProjects}
            archivedOpen={archivedOpen}
            busy={workspace.busy}
            actionsDisabled={Boolean(data.startupError)}
            onLookupChange={setLookupID}
            onLoadSession={handleLookupSubmit}
            onToggleSearch={() => setSearchOpen((open) => !open)}
            onRetryCatalog={() => { void data.refreshCatalog() }}
            onLoadMoreProjects={() => { void projectCatalog.loadMore() }}
            onLoadMoreSearch={() => { void searchCatalog.loadMore() }}
            onRetrySearch={() => { void searchCatalog.refresh() }}
            onOpenProject={() => { workspace.clearError(); setNewProjectOpen(true) }}
            onOpenSession={handleCreateSession}
            onDeleteSession={handleDeleteSession}
            onRenameSession={workspace.renameSession}
            onRevealSessionFile={workspace.revealSessionLog}
            onSelectProject={selectProject}
            onSelectSession={workspace.openOrActivateSession}
            onToggleProject={(id, nextCollapsed) =>
                setCollapsedProjects((current) => setRecordEntry(current, id, nextCollapsed))
            }
            onToggleArchived={() => setArchivedOpen((open) => !open)}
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
                    onSelectSession={handleSelectTab}
                    onRequestCloseSession={(id) => {
                        if (!workspace.closingSessionIds.has(id) && !workspace.deletingSessionIds.has(id)) {
                            setConfirmCloseSessionId(id)
                        }
                    }}
                    onToggleNavigation={workspace.toggleNavigation}
                    onRefreshCatalog={() => { void data.refreshCatalog() }}
                    onOpenOverview={workspace.activeView === 'session' ? activePage?.openOverview : undefined}
                />

                <div className="workspace-stage-body">
                    {data.startupError ? (
                        <div className="workbench-sheets">
                            <main className="main-panel workbench-sheet">
                                <StartupFailureGuide error={data.startupError} />
                            </main>
                        </div>
                    ) : (
                        <>
                            {workspace.openSessions.map((tab) => {
                                const tabProject = data.projectsById.get(tab.projectId)
                                // 项目详情尚在补查或读取失败时按 fail-closed 保持只读，确认启用态后立即解锁。
                                const tabReadOnly = tabProject ? tabProject.state === 'archived' : true
                                const sessionActive = workspace.activeView === 'session'
                                    && workspace.activeSessionId === tab.sessionId
                                const sessionDisabled = workspace.closingSessionIds.has(tab.sessionId)
                                    || workspace.deletingSessionIds.has(tab.sessionId)
                                    || projectCatalog.deletingProjectIds.has(tab.projectId)
                                    || projectCatalog.updatingProjectIds.has(tab.projectId)
                                const tabTitle = tab.title || recentTitlesById.get(tab.sessionId)

                                return (
                                    <ErrorBoundary
                                        key={tab.sessionId}
                                        resetKeys={[tab.sessionId]}
                                        onError={(error, info) => {
                                            console.error(
                                                '会话页签渲染失败。',
                                                { projectId: tab.projectId, sessionId: tab.sessionId },
                                                error,
                                                info,
                                            )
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
                                                                        setConfirmCloseSessionId(tab.sessionId)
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
                                            sessionID={tab.sessionId}
                                            projectID={tab.projectId}
                                            readOnly={tabReadOnly}
                                            title={tabTitle}
                                            projectName={tabProject?.name}
                                            catalog={data.catalog}
                                            active={sessionActive}
                                            disabled={sessionDisabled}
                                            sessionsCount={recentSessions.sessions.length}
                                            projectsCount={projectCatalog.projects.length}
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
                                        {workspace.activeView === 'project' && workspace.selectedProjectId ? (
                                            selectedProject ? (
                                                <>
                                                    <div className="workbench-sheet-head">
                                                        <div className="workbench-sheet-head-left">
                                                            <FolderOpen size={15} aria-hidden="true" />
                                                            <strong className="workbench-sheet-title">
                                                                {selectedProject.name}
                                                            </strong>
                                                            <span className="workbench-sheet-subtitle">项目概览</span>
                                                        </div>
                                                        <div className="workbench-sheet-head-right">
                                                            <span className="workbench-sheet-meta">
                                                                {overviewCount}
                                                            </span>
                                                        </div>
                                                    </div>
                                                    <ProjectOverview
                                                        project={selectedProject}
                                                        sessions={overviewSessions.sessions}
                                                        sessionsLoading={overviewSessions.loading}
                                                        sessionsLoaded={overviewSessions.loaded}
                                                        sessionsHasMore={overviewSessions.hasMore}
                                                        sessionsLoadingMore={overviewSessions.loadingMore}
                                                        sessionsError={overviewSessions.error}
                                                        selectedSessionID={workspace.activeSessionId}
                                                        openedSessionIDs={workspace.openSessionIds}
                                                        openTabCount={workspace.countProjectOpenTabs(projectId)}
                                                        closingSessionIds={workspace.closingSessionIds}
                                                        deletingSessionIds={workspace.deletingSessionIds}
                                                        deleting={projectCatalog.deletingProjectIds.has(projectId)}
                                                        updating={projectCatalog.updatingProjectIds.has(projectId)}
                                                        busy={workspace.busy}
                                                        onSelectSession={workspace.openOrActivateSession}
                                                        onOpenSession={handleCreateSession}
                                                        onEditProject={setEditingProject}
                                                        onRestoreProject={(project) => {
                                                            void workspace.restoreProject(project.id)
                                                        }}
                                                        onRequestDeleteProject={setConfirmDeleteProject}
                                                        onLoadMoreSessions={() => { void overviewSessions.loadMore() }}
                                                        onRetrySessions={() => { void overviewSessions.refresh() }}
                                                    />
                                                </>
                                            ) : (
                                                <AsyncStateView state={overviewProjectState} />
                                            )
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
                                                            {projectCount} 个项目 · {sessionCount} 个会话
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
                                                    sessionsCount={recentSessions.sessions.length}
                                                    projectsCount={projectCatalog.projects.length}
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
                    creating={projectCatalog.creating}
                    onCreate={projectCatalog.createProject}
                    onCreated={(project) => {
                        workspace.setSelectedProjectId(project.id)
                        workspace.setActiveView('project')
                        setCollapsedProjects((current) => setRecordEntry(current, project.id, false))
                    }}
                    onClose={() => setNewProjectOpen(false)}
                />
            )}

            {editingProject && (
                <EditProjectDialog
                    project={editingProject}
                    busy={projectCatalog.updatingProjectIds.has(editingProject.id)}
                    openTabCount={workspace.countProjectOpenTabs(editingProject.id)}
                    onSave={workspace.editProject}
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
                    onConfirm={() => { void confirmCloseSession() }}
                    onClose={() => setConfirmCloseSessionId('')}
                >
                    <p>
                        {closingTargetControls?.activeRun
                            ? '确认关闭将等待输入检查结束并停止本会话内的任务。未发送草稿会丢失，已保存的历史记录仍可重新打开。'
                            : '确认关闭该会话页签吗？未发送的草稿会丢失，已保存的历史记录会完整保留，不影响其他打开的会话。'}
                    </p>
                </ConfirmDialog>
            )}

            {confirmDeleteProject && (
                deleteProjectOpenTabs > 0 ? (
                    <ModalDialog
                        category="项目管理"
                        title={`无法删除项目“${confirmDeleteProject.name}”`}
                        closeLabel="关闭删除项目提示对话框"
                        size="compact"
                        onClose={() => setConfirmDeleteProject(null)}
                    >
                        <div className="modal-dialog-body">
                            <p>
                                该项目仍有 <strong>{deleteProjectOpenTabs}</strong> 个会话页签，
                                包括正在加载、关闭或删除的页签。
                            </p>
                            <p>
                                请先手动关闭全部关联页签后再删除项目，系统不会自动关闭您的页签或中断正在进行的会话操作。
                            </p>
                        </div>
                        <div className="modal-actions">
                            <button
                                className="modal-primary"
                                type="button"
                                onClick={() => setConfirmDeleteProject(null)}
                            >
                                我知道了
                            </button>
                        </div>
                    </ModalDialog>
                ) : (
                    <ConfirmDialog
                        category="项目管理"
                        title={`删除项目“${confirmDeleteProject.name}”？`}
                        closeLabel="关闭删除项目确认对话框"
                        confirmLabel={deletingTargetBusy ? '正在删除…' : '确认删除项目'}
                        danger
                        busy={deletingTargetBusy}
                        onConfirm={() => { void confirmDeleteProjectAction() }}
                        onClose={() => setConfirmDeleteProject(null)}
                    >
                        <p>
                            此操作会先归档项目，再永久删除全部会话及历史日志。
                            若部分清理失败，项目会保留归档状态和剩余会话，以便重试。
                        </p>
                        <p className="delete-project-safety-note">
                            本机代码目录 <code>{confirmDeleteProject.path}</code> <strong>不会被删除</strong>。
                        </p>
                    </ConfirmDialog>
                )
            )}
        </div>
    )
}

function StartupFailureGuide({ error }: { error: AppError }) {
    const isStorageError = hasErrorCode(error, 'storage.corrupted')
        || hasErrorCode(error, 'storage.incompatible_version')
        || hasErrorCode(error, 'execution.storage_error')
    const path = typeof error.params?.path === 'string' ? error.params.path : ''
    const field = typeof error.params?.field === 'string' ? error.params.field : ''
    const reason = typeof error.params?.reason === 'string' ? error.params.reason : ''

    return (
        <div className="scroll-region">
            <section className="page startup-failure-guide" role="alert" aria-labelledby="startup-failure-title">
                <div className="startup-failure-head">
                    <AlertTriangle size={22} strokeWidth={1.8} aria-hidden="true" />
                    <div>
                        <span className="section-label">
                            {isStorageError ? '本地存储初始化失败' : '启动期配置检查失败'}
                        </span>
                        <h1 id="startup-failure-title">
                            {isStorageError ? '请检查本地存储后重启' : '本地配置需要修复后重启'}
                        </h1>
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
                    {isStorageError ? (
                        <>
                            请先备份数据，检查磁盘空间、目录权限和数据版本，并查看 <code>.praxis/praxis.log</code>。
                            修复后请重启 Praxis，应用不会自动重置数据库。
                        </>
                    ) : (
                        <>
                            请在 <code>.praxis/config/</code> 中修改配置文件并重启应用。
                            详细诊断见 <code>.praxis/praxis.log</code>。
                        </>
                    )}
                </p>
            </section>
        </div>
    )
}
