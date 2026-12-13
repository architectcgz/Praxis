import { useCallback, useEffect, useEffectEvent, useMemo } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
    getRuntimeCatalog,
    subscribeTitles,
    withSignal,
    type AppError,
    type ModelCatalog,
    type Project,
} from '../../api'
import { hasErrorCode, toAppError } from '../../shared/errors'
import {
    projectCatalogKeys,
    useProjectData,
    useProjectDetails,
} from '../project/useProjectData'
import {
    invalidateSessionCatalog,
    patchSessionTitleInCache,
    sessionCatalogKeys,
    useSessionCatalog,
} from '../session/useSessionCatalog'

/** 运行期模型目录查询键（绝不以单数 'session' 开头）。 */
export const workspaceCatalogKeys = {
    runtimeCatalog: ['runtime-catalog'] as const,
} as const

function isStartupConfigurationFailure(error: AppError): boolean {
    return (
        hasErrorCode(error, 'configuration.read_failed')
        || hasErrorCode(error, 'configuration.invalid')
        || hasErrorCode(error, 'application.startup_failed')
    )
}

function isFatalStorageFailure(error: AppError): boolean {
    return (
        hasErrorCode(error, 'storage.corrupted')
        || hasErrorCode(error, 'storage.incompatible_version')
        || hasErrorCode(error, 'execution.storage_error')
    )
}

export type WorkspaceDataOptions = {
    openProjectIds: readonly string[]
    onTitleChanged?: (projectId: string, sessionId: string, title: string, updatedAt: string) => void
}

/**
 * 工作区目录与运行期基础数据协调（TanStack Query）：
 * - 启动并行拉取只读 RuntimeCatalog（useQuery）、项目首屏（useInfiniteQuery）与最近会话首屏（useInfiniteQuery）；
 * - 按需补查未落在已加载项目页中的打开页签项目详情，保障跨项目搜索打开的页签仍具备项目名与归档只读状态；
 * - 独立订阅 subscribeTitles，即时更新目录与页签标题并失效受影响会话查询以按服务端顺序重排，绝不触碰单数 'session' 页签缓存。
 */
export function useWorkspaceData({ openProjectIds, onTitleChanged }: WorkspaceDataOptions) {
    const queryClient = useQueryClient()

    const runtimeQuery = useQuery({
        queryKey: workspaceCatalogKeys.runtimeCatalog,
        queryFn: ({ signal }) => withSignal(signal, getRuntimeCatalog()),
    })

    const projectCatalog = useProjectData()
    const recentSessions = useSessionCatalog({
        mode: 'search',
        query: '',
        enabled: true,
    })

    const loadedProjectIds = useMemo(
        () => new Set(projectCatalog.projects.map((item) => item.id)),
        [projectCatalog.projects],
    )

    const missingProjectIds = useMemo(
        () => openProjectIds.filter((id) => Boolean(id) && !loadedProjectIds.has(id)),
        [openProjectIds, loadedProjectIds],
    )

    const missingProjectDetails = useProjectDetails(missingProjectIds)

    const projectsById = useMemo<ReadonlyMap<string, Project>>(() => {
        const map = new Map<string, Project>()
        for (const project of projectCatalog.projects) {
            map.set(project.id, project)
        }
        for (const [id, project] of missingProjectDetails) {
            if (!map.has(id)) {
                map.set(id, project)
            }
        }
        return map
    }, [projectCatalog.projects, missingProjectDetails])

    const handleTitleChanged = useEffectEvent((
        event: Parameters<Parameters<typeof subscribeTitles>[0]>[0],
    ) => {
        patchSessionTitleInCache(
            queryClient,
            event.projectId,
            event.sessionId,
            event.data.title,
            event.data.updatedAt,
        )
        onTitleChanged?.(
            event.projectId,
            event.sessionId,
            event.data.title,
            event.data.updatedAt,
        )
        // 标题写入会推进 updated_at，失效对应项目分页与跨项目检索缓存以按服务端顺序重排。
        invalidateSessionCatalog(queryClient, event.projectId)
    })

    useEffect(() => subscribeTitles((event) => handleTitleChanged(event)), [])

    const { clearError: clearProjectError } = projectCatalog

    const refreshCatalog = useCallback(async () => {
        clearProjectError()
        await Promise.all([
            queryClient.invalidateQueries({ queryKey: workspaceCatalogKeys.runtimeCatalog }),
            queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list }),
            queryClient.invalidateQueries({ queryKey: projectCatalogKeys.detailRoot }),
            queryClient.invalidateQueries({ queryKey: sessionCatalogKeys.all }),
        ])
    }, [clearProjectError, queryClient])

    const clearError = useCallback(() => {
        clearProjectError()
    }, [clearProjectError])

    const runtimeError = runtimeQuery.error ? toAppError(runtimeQuery.error) : null
    // 目录刷新或写操作失败不能卸载已经打开的页签，启动故障由只读运行目录判定。
    const startupError: AppError | null = !runtimeQuery.data && runtimeError && (
        isStartupConfigurationFailure(runtimeError) || isFatalStorageFailure(runtimeError)
    )
        ? runtimeError
        : null

    const catalog: ModelCatalog | null = runtimeQuery.data?.catalog ?? null
    const initialLoading = !openProjectIds.length && (runtimeQuery.isLoading || projectCatalog.loading)
    const refreshing = projectCatalog.refreshing || recentSessions.refreshing || runtimeQuery.isFetching
    const generalError = startupError
        ? null
        : (runtimeError ?? projectCatalog.error ?? recentSessions.error)

    return {
        catalog,
        startupError,
        initialLoading,
        refreshing,
        generalError,
        projectsById,
        projectCatalog,
        recentSessions,
        refreshCatalog,
        clearError,
    }
}
