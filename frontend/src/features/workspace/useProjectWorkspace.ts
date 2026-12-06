import { useCallback, useEffect, useRef, useState } from 'react'
import { useSessionCommands } from '../session/useSessionCommands'
import { readSessionViewPreference, writeSessionViewPreference } from './sessionPreference'
import { useWorkspaceData } from './useWorkspaceData'

export type WorkspaceView = 'session' | 'project'

/**
 * 工作区总编排 Hook：
 * - 以清晰的结构化归属暴露 data 子对象与工作区编排状态，绝不展开透传或静默覆盖同名字段；
 * - 维护去重多页签集合 openSessionIds、closingSessionIds 与 860px 窄窗抽屉延迟折叠保护。
 */
export function useProjectWorkspace() {
    const [openSessionIds, setOpenSessionIds] = useState<string[]>([])
    const [activeSessionId, setActiveSessionId] = useState('')
    const [activeView, setActiveView] = useState<WorkspaceView>('session')
    const [selectedProjectId, setSelectedProjectId] = useState('')

    const [closingSessionIds, setClosingSessionIds] = useState<ReadonlySet<string>>(() => new Set())
    const closingRef = useRef(new Set<string>())

    const [isNarrow, setIsNarrow] = useState(() => window.matchMedia('(max-width: 860px)').matches)
    const [desktopSidebarOpen, setDesktopSidebarOpen] = useState(() => readSessionViewPreference().sidebarOpen)
    const [drawerOpen, setDrawerOpen] = useState(false)
    const [drawerInnerModalOpen, setDrawerInnerModalOpen] = useState(false)
    const [pendingDrawerCloseAfterModal, setPendingDrawerCloseAfterModal] = useState(false)

    const openIdsRef = useRef<string[]>([])
    const activeSessionRef = useRef('')

    const data = useWorkspaceData(openSessionIds)

    // 同步 860px 断点（与 styles/workspace/responsive.css 严格一致）。
    useEffect(() => {
        const media = window.matchMedia('(max-width: 860px)')
        const onChange = (event: MediaQueryListEvent) => {
            setIsNarrow(event.matches)
            if (!event.matches) {
                // 窗口变宽超过 860px：若有内层确认/编辑弹窗未关闭，延迟等待关闭后再切回桌面固定侧栏。
                if (drawerInnerModalOpen) {
                    setPendingDrawerCloseAfterModal(true)
                } else {
                    setDrawerOpen(false)
                }
            }
        }
        media.addEventListener('change', onChange)
        return () => media.removeEventListener('change', onChange)
    }, [drawerInnerModalOpen])

    useEffect(() => {
        if (!drawerInnerModalOpen && pendingDrawerCloseAfterModal && !isNarrow) {
            setDrawerOpen(false)
            setPendingDrawerCloseAfterModal(false)
        }
    }, [drawerInnerModalOpen, pendingDrawerCloseAfterModal, isNarrow])

    const toggleNavigation = useCallback(() => {
        if (isNarrow) {
            setDrawerOpen((open) => !open)
            return
        }
        setDesktopSidebarOpen((open) => {
            const next = !open
            writeSessionViewPreference({ sidebarOpen: next })
            return next
        })
    }, [isNarrow])

    const closeNavigation = useCallback(() => {
        if (isNarrow) {
            setDrawerOpen(false)
            return
        }
        setDesktopSidebarOpen(false)
        writeSessionViewPreference({ sidebarOpen: false })
    }, [isNarrow])

    const openOrActivateSession = useCallback((sessionId: string) => {
        if (!sessionId || closingRef.current.has(sessionId)) return
        activeSessionRef.current = sessionId
        setActiveSessionId(sessionId)
        setActiveView('session')
        if (!openIdsRef.current.includes(sessionId)) {
            const next = openIdsRef.current.concat(sessionId)
            openIdsRef.current = next
            setOpenSessionIds(next)
        }
        if (isNarrow) {
            setDrawerOpen(false)
        }
    }, [isNarrow])

    const unloadSessions = useCallback((idsToUnload: ReadonlySet<string>) => {
        if (idsToUnload.size === 0) return
        const remaining = openIdsRef.current.filter((id) => !idsToUnload.has(id))
        openIdsRef.current = remaining
        setOpenSessionIds(remaining)
        if (idsToUnload.has(activeSessionRef.current)) {
            const fallback = remaining.at(-1) ?? ''
            activeSessionRef.current = fallback
            setActiveSessionId(fallback)
        }
    }, [])

    const markSessionClosing = useCallback((sessionId: string, closing: boolean) => {
        if (closing) closingRef.current.add(sessionId)
        else closingRef.current.delete(sessionId)
        setClosingSessionIds(new Set(closingRef.current))
    }, [])

    const sessionCommands = useSessionCommands({
        onSessionCreated: async (session) => {
            await data.refreshCatalog()
            openOrActivateSession(session.id)
        },
        onSessionDeleted: async (sessionId) => {
            unloadSessions(new Set([sessionId]))
            data.sessionCatalog.removeSession(sessionId)
            await data.refreshCatalog()
        },
        onSessionRenamed: (session) => {
            data.sessionCatalog.updateSessionTitle(session.id, session.title, session.updatedAt)
        },
    })

    const deletingProjectIds = data.projectCatalog.deletingProjectIds

    const createNewSession = useCallback(async (projectId: string): Promise<boolean> => {
        if (deletingProjectIds.has(projectId)) return false
        const created = await sessionCommands.createNewSession(projectId)
        return created !== null
    }, [deletingProjectIds, sessionCommands])

    const renameSession = useCallback(async (
        projectId: string,
        sessionId: string,
        expectedTitle: string,
        nextTitle: string,
    ): Promise<boolean> => {
        if (closingRef.current.has(sessionId) || deletingProjectIds.has(projectId)) return false
        const updated = await sessionCommands.renameSession(projectId, sessionId, expectedTitle, nextTitle)
        return updated !== null
    }, [deletingProjectIds, sessionCommands])

    const deleteSession = useCallback(async (projectId: string, sessionId: string): Promise<boolean> => {
        if (closingRef.current.has(sessionId) || deletingProjectIds.has(projectId)) return false
        markSessionClosing(sessionId, true)
        try {
            return await sessionCommands.deleteSession(projectId, sessionId)
        } finally {
            markSessionClosing(sessionId, false)
        }
    }, [deletingProjectIds, markSessionClosing, sessionCommands])

    const deleteProjectCascade = useCallback(async (projectId: string): Promise<boolean> => {
        const affectedSessionIds = new Set(
            data.sessionCatalog.sessions.filter((item) => item.projectId === projectId).map((item) => item.id),
        )
        const removed = await data.projectCatalog.removeProject(projectId)
        if (!removed) return false
        unloadSessions(affectedSessionIds)
        data.sessionCatalog.removeProjectSessions(projectId)
        if (selectedProjectId === projectId) {
            setSelectedProjectId('')
            setActiveView('session')
        }
        await data.refreshCatalog()
        return true
    }, [data, selectedProjectId, unloadSessions])

    const clearDataError = data.clearError
    const clearSessionCmdError = sessionCommands.clearError
    const clearError = useCallback(() => {
        clearDataError()
        clearSessionCmdError()
    }, [clearDataError, clearSessionCmdError])

    const combinedError = sessionCommands.error ?? data.generalError
    const errorMessage = combinedError?.message ?? ''

    return {
        data,
        openSessionIds,
        activeSessionId,
        activeView,
        setActiveView,
        selectedProjectId,
        setSelectedProjectId,
        closingSessionIds,
        markSessionClosing,
        unloadSessions,
        openOrActivateSession,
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
        deleteProjectCascade,
        revealSessionLog: sessionCommands.revealSessionLog,
        busy: sessionCommands.busy,
        errorMessage,
        clearError,
    }
}
