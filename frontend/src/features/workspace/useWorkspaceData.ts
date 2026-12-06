import { useCallback, useEffect, useRef, useState } from 'react'
import {
    getRuntimeCatalog,
    subscribeSessionEvents,
    type AppError,
    type ApprovalMode,
    type ModelCatalog,
} from '../../api'
import { hasErrorCode, toAppError } from '../../shared/errors'
import { useProjectData } from '../project/useProjectData'
import { useSessionCatalog } from '../session/useSessionCatalog'

function isStartupConfigurationFailure(error: AppError): boolean {
    return (
        hasErrorCode(error, 'configuration.read_failed')
        || hasErrorCode(error, 'configuration.invalid')
        || hasErrorCode(error, 'application.startup_failed')
    )
}

/**
 * 工作区数据初始化与非破坏性刷新：
 * - 启动并行拉取只读 RuntimeCatalog、项目列表（含损坏清单）与会话目录；
 * - 严格区分启动配置损坏（startupError）与合法空模型目录；
 * - 刷新目录绝不清空已打开会话的 SessionStore、草稿或滚动位置。
 */
export function useWorkspaceData(openSessionIds: readonly string[]) {
    const [catalog, setCatalog] = useState<ModelCatalog | null>(null)
    const [defaultApprovalMode, setDefaultApprovalMode] = useState<ApprovalMode>('ask')
    const [runtimeLoaded, setRuntimeLoaded] = useState(false)
    const [startupError, setStartupError] = useState<AppError | null>(null)
    const [catalogError, setCatalogError] = useState<AppError | null>(null)

    const catalogRequestRef = useRef(0)
    const projectData = useProjectData()
    const sessionCatalog = useSessionCatalog()
    const { refreshProjects, clearError: clearProjectsError } = projectData
    const { refreshSessions, updateSessionTitle, clearError: clearSessionsError } = sessionCatalog

    const loadRuntimeCatalog = useCallback(async () => {
        try {
            const runtime = await getRuntimeCatalog()
            setCatalog(runtime.catalog)
            setDefaultApprovalMode(runtime.defaultApprovalMode)
            setStartupError(null)
        } catch (reason) {
            const appErr = toAppError(reason)
            if (isStartupConfigurationFailure(appErr)) {
                setStartupError(appErr)
            } else {
                setCatalogError(appErr)
            }
        } finally {
            setRuntimeLoaded(true)
        }
    }, [])

    const refreshCatalog = useCallback(async () => {
        const requestId = ++catalogRequestRef.current
        setCatalogError(null)
        try {
            await Promise.all([refreshProjects(), refreshSessions('')])
            if (catalogRequestRef.current !== requestId) return
        } catch (reason) {
            if (catalogRequestRef.current !== requestId) return
            const appErr = toAppError(reason)
            if (isStartupConfigurationFailure(appErr)) {
                setStartupError(appErr)
            } else {
                setCatalogError(appErr)
            }
        }
    }, [refreshProjects, refreshSessions])

    useEffect(() => {
        void loadRuntimeCatalog()
        void refreshCatalog()
        return () => {
            catalogRequestRef.current += 1
        }
    }, [loadRuntimeCatalog, refreshCatalog])

    // 复用静态事件通道按 sessionId 引用计数路由同步标题变更，不额外建立重复 Wails 监听。
    useEffect(() => {
        if (openSessionIds.length === 0) return
        const unsubscribers = openSessionIds.map((id) => subscribeSessionEvents(id, (event) => {
            if (event.kind === 'session_title_changed') {
                updateSessionTitle(id, event.data.title, event.data.updatedAt)
            }
        }))
        return () => {
            for (const unsub of unsubscribers) unsub()
        }
    }, [openSessionIds, updateSessionTitle])

    const clearError = useCallback(() => {
        setCatalogError(null)
        clearProjectsError()
        clearSessionsError()
    }, [clearProjectsError, clearSessionsError])

    const initialLoading = !runtimeLoaded && !projectData.loaded && !sessionCatalog.loaded
    const refreshing = projectData.loading || sessionCatalog.loading
    const generalError = catalogError ?? projectData.error ?? sessionCatalog.error

    return {
        catalog,
        defaultApprovalMode,
        startupError,
        initialLoading,
        refreshing,
        generalError,
        projectCatalog: projectData,
        sessionCatalog,
        refreshCatalog,
        retryRuntimeCatalog: loadRuntimeCatalog,
        clearError,
    }
}
