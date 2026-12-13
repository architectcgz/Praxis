import { useCallback, useMemo } from 'react'
import {
    useInfiniteQuery,
    type InfiniteData,
    type QueryClient,
} from '@tanstack/react-query'
import {
    listSessions,
    searchSessions,
    withSignal,
    type AppError,
    type PageCursor,
    type Session,
} from '../../api'
import { toAppError } from '../../shared/errors'

type SessionList = Awaited<ReturnType<typeof listSessions>>

/**
 * 会话目录查询键：统一以复数 'sessions' 开头，避免与单数 'session' 页签缓存冲突。
 */
export const sessionCatalogKeys = {
    all: ['sessions'] as const,
    project: (projectId: string) => ['sessions', 'project', projectId] as const,
    searchRoot: ['sessions', 'search'] as const,
    search: (query: string) => ['sessions', 'search', query] as const,
} as const

/** 首屏尚无数据时 invalidateQueries 默认复用旧请求。写入后必须重新读，避免旧首屏覆盖事件。 */
export function invalidateSessionCatalog(client: QueryClient, projectId: string) {
    for (const queryKey of [sessionCatalogKeys.project(projectId), sessionCatalogKeys.searchRoot]) {
        void client.cancelQueries({ queryKey, predicate: (query) => query.state.data === undefined })
        void client.invalidateQueries({ queryKey })
    }
}

export type SessionCatalogOptions =
    | {
        mode: 'project'
        projectId: string
        enabled?: boolean
    }
    | {
        mode: 'search'
        query: string
        enabled?: boolean
    }

export type SessionCatalogController = {
    sessions: Session[]
    loading: boolean
    loaded: boolean
    refreshing: boolean
    loadingMore: boolean
    hasMore: boolean
    error: AppError | null
    loadMore: () => Promise<void>
    refresh: () => Promise<void>
}

function flattenSessionPages(pages: readonly SessionList[] | undefined): Session[] {
    if (!pages || pages.length === 0) return []
    const seen = new Set<string>()
    const result: Session[] = []
    for (const page of pages) {
        for (const item of page.sessions ?? []) {
            if (seen.has(item.id)) continue
            seen.add(item.id)
            result.push(item)
        }
    }
    return result
}

/** 标题事件到达时就地更新已缓存目录中的标题与更新时间，随后由失效查询按服务端排序重排。 */
export function patchSessionTitleInCache(
    client: QueryClient,
    projectId: string,
    sessionId: string,
    title: string,
    updatedAt: string,
): void {
    client.setQueriesData<InfiniteData<SessionList, PageCursor | undefined>>(
        { queryKey: sessionCatalogKeys.all },
        (current) => {
            if (!current) return current
            let changed = false
            const pages = current.pages.map((page) => {
                const list = page.sessions
                if (!list || list.length === 0) return page
                let pageChanged = false
                const nextSessions = list.map((item) => {
                    if (item.projectId !== projectId || item.id !== sessionId) return item
                    if (item.title === title && item.updatedAt === updatedAt) return item
                    pageChanged = true
                    changed = true
                    return { ...item, title, updatedAt }
                })
                return pageChanged ? { ...page, sessions: nextSessions } : page
            })
            return changed ? { ...current, pages } : current
        },
    )
}

/** 会话删除成功后立即从已缓存目录页剔除该条目，减少列表闪烁。 */
export function removeSessionFromCache(
    client: QueryClient,
    projectId: string,
    sessionId: string,
): void {
    client.setQueriesData<InfiniteData<SessionList, PageCursor | undefined>>(
        { queryKey: sessionCatalogKeys.all },
        (current) => {
            if (!current) return current
            let changed = false
            const pages = current.pages.map((page) => {
                const list = page.sessions
                if (!list || list.length === 0) return page
                const nextSessions = list.filter(
                    (item) => !(item.projectId === projectId && item.id === sessionId),
                )
                if (nextSessions.length === list.length) return page
                changed = true
                return { ...page, sessions: nextSessions }
            })
            return changed ? { ...current, pages } : current
        },
    )
}

/**
 * 基于 TanStack Query useInfiniteQuery 的会话目录分页 Hook：
 * - mode='project' 按指定项目分页（侧栏展开项目与项目概览共享同一缓存）；
 * - mode='search' 跨项目检索并保留双坐标，支持按需续页与切换查询自动取消旧请求。
 */
export function useSessionCatalog(options: SessionCatalogOptions): SessionCatalogController {
    const isProject = options.mode === 'project'
    const projectId = isProject ? options.projectId : ''
    const normalizedQuery = isProject ? '' : options.query.trim()
    const enabled = isProject
        ? (options.enabled ?? true) && Boolean(projectId)
        : (options.enabled ?? true)

    const queryKey = isProject
        ? sessionCatalogKeys.project(projectId)
        : sessionCatalogKeys.search(normalizedQuery)

    const query = useInfiniteQuery<
        SessionList,
        Error,
        InfiniteData<SessionList, PageCursor | undefined>,
        readonly unknown[],
        PageCursor | undefined
    >({
        queryKey,
        initialPageParam: undefined,
        queryFn: ({ pageParam, signal }) => withSignal(
            signal,
            isProject
                ? listSessions(projectId, pageParam)
                : searchSessions(normalizedQuery, pageParam),
        ),
        getNextPageParam: (lastPage) => lastPage.next ?? undefined,
        enabled,
    })

    const sessions = useMemo(
        () => flattenSessionPages(query.data?.pages),
        [query.data?.pages],
    )

    const { hasNextPage, isFetchingNextPage, fetchNextPage, refetch } = query

    const loadMore = useCallback(async () => {
        if (!hasNextPage || isFetchingNextPage) return
        await fetchNextPage({ cancelRefetch: false })
    }, [fetchNextPage, hasNextPage, isFetchingNextPage])

    const refresh = useCallback(async () => {
        await refetch()
    }, [refetch])

    const error = query.error ? toAppError(query.error) : null

    return {
        sessions,
        loading: query.isLoading,
        loaded: query.data !== undefined,
        refreshing: query.isFetching && !query.isFetchingNextPage,
        loadingMore: query.isFetchingNextPage,
        hasMore: Boolean(query.hasNextPage),
        error,
        loadMore,
        refresh,
    }
}
