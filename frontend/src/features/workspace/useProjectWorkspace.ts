import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { AppError, type Project, type UpdateProjectRequest } from '../../api'
import { projectCatalogKeys } from '../project/useProjectData'
import { useSessionCommands } from '../session/useSessionCommands'
import { readSessionViewPreference, writeSessionViewPreference } from './sessionPreference'
import { useWorkspaceData } from './useWorkspaceData'

export type WorkspaceView = 'session' | 'project'

export type OpenSessionTab = {
    projectId: string
    sessionId: string
    title: string
}

/**
 * 工作区总编排 Hook：
 * - 按 (projectId, sessionId) 双坐标固化已打开页签 openSessions，即使项目不在当前目录页也可打开并保活；
 * - 严格区分 closingSessionIds（正在关闭）与 deletingSessionIds（正在删除），共享互斥禁点且互不升级；
 * - 存在关联页签时阻止归档或删除项目并给出明确提示，绝不自动关闭页签。
 */
export function useProjectWorkspace() {
    const queryClient = useQueryClient()
    const [openSessions, setOpenSessions] = useState<OpenSessionTab[]>([])
    const [activeSessionId, setActiveSessionId] = useState('')
    const [activeView, setActiveView] = useState<WorkspaceView>('session')
    const [selectedProjectId, setSelectedProjectId] = useState('')
    const [workspaceError, setWorkspaceError] = useState<AppError | null>(null)

    const [closingSessionIds, setClosingSessionIds] = useState<ReadonlySet<string>>(() => new Set())
    const closingRef = useRef(new Set<string>())

    const [isNarrow, setIsNarrow] = useState(() => window.matchMedia('(max-width: 860px)').matches)
    const [desktopSidebarOpen, setDesktopSidebarOpen] = useState(() => readSessionViewPreference().sidebarOpen)
    const [drawerOpen, setDrawerOpen] = useState(false)
    const [drawerInnerModalOpen, setDrawerInnerModalOpen] = useState(false)
    const [pendingDrawerCloseAfterModal, setPendingDrawerCloseAfterModal] = useState(false)

    const openSessionsRef = useRef<OpenSessionTab[]>([])
    const activeSessionRef = useRef('')

    const openProjectIds = useMemo(
        () => openSessions.map((tab) => tab.projectId),
        [openSessions],
    )
    const openSessionIds = useMemo(
        () => openSessions.map((tab) => tab.sessionId),
        [openSessions],
    )

    const syncTabTitle = useCallback((projectId: string, sessionId: string, title: string) => {
        const current = openSessionsRef.current
        const index = current.findIndex(
            (tab) => tab.projectId === projectId && tab.sessionId === sessionId,
        )
        if (index < 0 || current[index].title === title) return
        const next = current.map((tab, i) => (i === index ? { ...tab, title } : tab))
        openSessionsRef.current = next
        setOpenSessions(next)
    }, [])

    const data = useWorkspaceData({
        openProjectIds,
        onTitleChanged: syncTabTitle,
    })

    // 同步 860px 断点（与 styles/workspace/responsive.css 严格一致）。
    const handleMediaChange = useEffectEvent((event: MediaQueryListEvent) => {
        setIsNarrow(event.matches)
        if (!event.matches) {
            // 窗口变宽超过 860px：若有内层确认/编辑弹窗未关闭，延迟等待关闭后再切回桌面固定侧栏。
            if (drawerInnerModalOpen) {
                setPendingDrawerCloseAfterModal(true)
            } else {
                setDrawerOpen(false)
            }
        }
    })

    useEffect(() => {
        const media = window.matchMedia('(max-width: 860px)')
        media.addEventListener('change', handleMediaChange)
        return () => media.removeEventListener('change', handleMediaChange)
    }, [])

    useEffect(() => {
        if (!drawerInnerModalOpen && pendingDrawerCloseAfterModal && !isNarrow) {
            setDrawerOpen(false)
            setPendingDrawerCloseAfterModal(false)
        }
    }, [drawerInnerModalOpen, pendingDrawerCloseAfterModal, isNarrow])

    useEffect(() => {
        writeSessionViewPreference({ sidebarOpen: desktopSidebarOpen })
    }, [desktopSidebarOpen])

    const toggleNavigation = useCallback(() => {
        if (isNarrow) {
            setDrawerOpen((open) => !open)
            return
        }
        setDesktopSidebarOpen((open) => !open)
    }, [isNarrow])

    const closeNavigation = useCallback(() => {
        if (isNarrow) {
            setDrawerOpen(false)
            return
        }
        setDesktopSidebarOpen(false)
    }, [isNarrow])

    const unloadSession = useCallback((sessionId: string) => {
        if (!sessionId) return
        const remaining = openSessionsRef.current.filter((tab) => tab.sessionId !== sessionId)
        if (remaining.length === openSessionsRef.current.length) return
        openSessionsRef.current = remaining
        setOpenSessions(remaining)
        if (activeSessionRef.current === sessionId) {
            const fallback = remaining.at(-1)?.sessionId ?? ''
            activeSessionRef.current = fallback
            setActiveSessionId(fallback)
        }
    }, [])

    const markSessionClosing = useCallback((sessionId: string, closing: boolean) => {
        if (closing) closingRef.current.add(sessionId)
        else closingRef.current.delete(sessionId)
        setClosingSessionIds(new Set(closingRef.current))
    }, [])

    const openOrActivateSessionCore = useCallback((
        projectId: string,
        sessionId: string,
        initialTitle = '',
    ) => {
        if (!projectId || !sessionId) return
        activeSessionRef.current = sessionId
        setActiveSessionId(sessionId)
        setActiveView('session')

        const current = openSessionsRef.current
        const existingIndex = current.findIndex((tab) => tab.sessionId === sessionId)
        if (existingIndex < 0) {
            const next = current.concat({ projectId, sessionId, title: initialTitle })
            openSessionsRef.current = next
            setOpenSessions(next)
        } else if (initialTitle && !current[existingIndex].title) {
            const next = current.map((tab, i) => (
                i === existingIndex ? { ...tab, title: initialTitle } : tab
            ))
            openSessionsRef.current = next
            setOpenSessions(next)
        }

        if (isNarrow) {
            setDrawerOpen(false)
        }
    }, [isNarrow])

    const sessionCommands = useSessionCommands({
        onSessionCreated: (created) => {
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list })
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.detail(created.projectId) })
            openOrActivateSessionCore(created.projectId, created.id, created.title)
        },
        onSessionDeleted: (_projectId, sessionId) => {
            unloadSession(sessionId)
        },
    })

    const { isSessionDeleting } = sessionCommands

    const openOrActivateSession = useCallback((
        projectId: string,
        sessionId: string,
        initialTitle = '',
    ) => {
        if (!projectId || !sessionId) return
        if (closingRef.current.has(sessionId) || isSessionDeleting(sessionId)) return
        openOrActivateSessionCore(projectId, sessionId, initialTitle)
    }, [isSessionDeleting, openOrActivateSessionCore])

    const {
        deletingProjectIds,
        updatingProjectIds,
        editProject: editProjectMutation,
        restoreProject: restoreProjectMutation,
        removeProject: removeProjectMutation,
    } = data.projectCatalog
    const {
        createNewSession: createSessionMutation,
        renameSession: renameSessionMutation,
        deleteSession: deleteSessionMutation,
    } = sessionCommands

    const countProjectOpenTabs = useCallback(
        (projectId: string) => openSessions.filter((tab) => tab.projectId === projectId).length,
        [openSessions],
    )

    const createNewSession = useCallback(async (projectId: string): Promise<boolean> => {
        if (!projectId || deletingProjectIds.has(projectId) || updatingProjectIds.has(projectId)) {
            return false
        }
        setWorkspaceError(null)
        return createSessionMutation(projectId)
    }, [createSessionMutation, deletingProjectIds, updatingProjectIds])

    const renameSession = useCallback(async (
        projectId: string,
        sessionId: string,
        expectedTitle: string,
        nextTitle: string,
    ): Promise<boolean> => {
        if (
            closingRef.current.has(sessionId)
            || isSessionDeleting(sessionId)
            || deletingProjectIds.has(projectId)
            || updatingProjectIds.has(projectId)
        ) {
            return false
        }
        setWorkspaceError(null)
        return renameSessionMutation(projectId, sessionId, expectedTitle, nextTitle)
    }, [deletingProjectIds, isSessionDeleting, renameSessionMutation, updatingProjectIds])

    const deleteSession = useCallback(async (projectId: string, sessionId: string): Promise<boolean> => {
        if (
            closingRef.current.has(sessionId)
            || isSessionDeleting(sessionId)
            || deletingProjectIds.has(projectId)
            || updatingProjectIds.has(projectId)
        ) {
            return false
        }
        setWorkspaceError(null)
        return deleteSessionMutation(projectId, sessionId)
    }, [deleteSessionMutation, deletingProjectIds, isSessionDeleting, updatingProjectIds])

    const editProject = useCallback(async (
        projectId: string,
        req: UpdateProjectRequest,
    ): Promise<Project> => {
        if (req.state === 'archived' && openSessionsRef.current.some((tab) => tab.projectId === projectId)) {
            throw new AppError('request.conflict', { resource: 'project', reason: 'sessions_open' })
        }
        setWorkspaceError(null)
        return editProjectMutation(projectId, req)
    }, [editProjectMutation])

    const restoreProject = useCallback(async (projectId: string): Promise<boolean> => {
        setWorkspaceError(null)
        return restoreProjectMutation(projectId)
    }, [restoreProjectMutation])

    const deleteProject = useCallback(async (projectId: string): Promise<boolean> => {
        if (openSessionsRef.current.some((tab) => tab.projectId === projectId)) {
            setWorkspaceError(
                new AppError('request.conflict', { resource: 'project', reason: 'sessions_open' }),
            )
            return false
        }
        setWorkspaceError(null)
        const removed = await removeProjectMutation(projectId)
        if (!removed) return false
        if (selectedProjectId === projectId) {
            setSelectedProjectId('')
            setActiveView('session')
        }
        return true
    }, [removeProjectMutation, selectedProjectId])

    const clearDataError = data.clearError
    const clearSessionCmdError = sessionCommands.clearError
    const clearError = useCallback(() => {
        setWorkspaceError(null)
        clearDataError()
        clearSessionCmdError()
    }, [clearDataError, clearSessionCmdError])

    const combinedError = workspaceError ?? sessionCommands.error ?? data.generalError
    const errorMessage = combinedError?.message ?? ''

    return {
        data,
        openSessions,
        openSessionIds,
        activeSessionId,
        activeView,
        setActiveView,
        selectedProjectId,
        setSelectedProjectId,
        closingSessionIds,
        deletingSessionIds: sessionCommands.deletingSessionIds,
        markSessionClosing,
        unloadSession,
        openOrActivateSession,
        countProjectOpenTabs,
        isNarrow,
        navigationOpen: isNarrow ? drawerOpen : desktopSidebarOpen,
        drawerOpen,
        setDrawerOpen,
        setDrawerInnerModalOpen,
        toggleNavigation,
        closeNavigation,
        createNewSession,
        renameSession,
        deleteSession,
        closeSessionFallback: sessionCommands.closeSessionFallback,
        editProject,
        restoreProject,
        deleteProject,
        revealSessionLog: sessionCommands.revealSessionLog,
        busy: sessionCommands.busy,
        errorMessage,
        clearError,
    }
}
