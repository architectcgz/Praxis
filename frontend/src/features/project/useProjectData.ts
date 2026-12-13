import { useCallback, useMemo, useRef, useState } from 'react'
import {
    useInfiniteQuery,
    useMutation,
    useQueries,
    useQuery,
    useQueryClient,
    type InfiniteData,
    type QueryClient,
} from '@tanstack/react-query'
import {
    AppError,
    ProjectState,
    createProject as createProjectApi,
    deleteProject as deleteProjectApi,
    getProject,
    listProjects,
    updateProject as updateProjectApi,
    withSignal,
    type CreateProjectRequest,
    type InvalidProjectEntry,
    type PageCursor,
    type Project,
    type UpdateProjectRequest,
} from '../../api'
import { toAppError } from '../../shared/errors'
import { invalidateSessionCatalog, sessionCatalogKeys } from '../session/useSessionCatalog'

type ProjectList = Awaited<ReturnType<typeof listProjects>>

/** 项目目录与单项目详情查询键（绝不以单数 'session' 开头）。 */
export const projectCatalogKeys = {
    list: ['projects'] as const,
    detailRoot: ['project'] as const,
    detail: (projectId: string) => ['project', projectId] as const,
} as const

export type ProjectDataController = {
    projects: Project[]
    invalidProjects: InvalidProjectEntry[]
    loading: boolean
    refreshing: boolean
    loaded: boolean
    hasMore: boolean
    loadingMore: boolean
    creating: boolean
    error: AppError | null
    deletingProjectIds: ReadonlySet<string>
    updatingProjectIds: ReadonlySet<string>
    loadMore: () => Promise<void>
    refreshProjects: () => Promise<void>
    createProject: (req: CreateProjectRequest) => Promise<Project>
    editProject: (projectId: string, req: UpdateProjectRequest) => Promise<Project>
    restoreProject: (projectId: string) => Promise<boolean>
    removeProject: (projectId: string) => Promise<boolean>
    clearError: () => void
}

function flattenProjectPages(pages: readonly ProjectList[] | undefined): {
    projects: Project[]
    invalidProjects: InvalidProjectEntry[]
} {
    if (!pages || pages.length === 0) {
        return { projects: [], invalidProjects: [] }
    }
    const seenProjects = new Set<string>()
    const seenInvalid = new Set<string>()
    const projects: Project[] = []
    const invalidProjects: InvalidProjectEntry[] = []

    for (const page of pages) {
        for (const item of page.projects ?? []) {
            if (seenProjects.has(item.id)) continue
            seenProjects.add(item.id)
            projects.push(item)
        }
        for (const item of page.invalid ?? []) {
            const key = `${item.id}\0${item.path}`
            if (seenInvalid.has(key)) continue
            seenInvalid.add(key)
            invalidProjects.push(item)
        }
    }
    return { projects, invalidProjects }
}

function patchProjectInListCache(client: QueryClient, updated: Project): void {
    client.setQueryData<InfiniteData<ProjectList, PageCursor | undefined>>(
        projectCatalogKeys.list,
        (current) => {
            if (!current) return current
            let changed = false
            const pages = current.pages.map((page) => {
                const list = page.projects
                if (!list || list.length === 0) return page
                let pageChanged = false
                const nextProjects = list.map((item) => {
                    if (item.id !== updated.id) return item
                    pageChanged = true
                    changed = true
                    return updated
                })
                return pageChanged ? { ...page, projects: nextProjects } : page
            })
            return changed ? { ...current, pages } : current
        },
    )
}

function removeProjectFromListCache(client: QueryClient, projectId: string): void {
    client.setQueryData<InfiniteData<ProjectList, PageCursor | undefined>>(
        projectCatalogKeys.list,
        (current) => {
            if (!current) return current
            let changed = false
            const pages = current.pages.map((page) => {
                const list = page.projects
                if (!list || list.length === 0) return page
                const nextProjects = list.filter((item) => item.id !== projectId)
                if (nextProjects.length === list.length) return page
                changed = true
                return { ...page, projects: nextProjects }
            })
            return changed ? { ...current, pages } : current
        },
    )
}

/** 按项目 ID 查询单项目详情，用于项目概览及未落在当前目录页的项目解析。 */
export function useProjectDetail(projectId: string, enabled = true) {
    const query = useQuery({
        queryKey: projectCatalogKeys.detail(projectId),
        queryFn: ({ signal }) => withSignal(signal, getProject(projectId)),
        enabled: enabled && Boolean(projectId),
    })

    return {
        project: query.data ?? null,
        loading: query.isLoading,
        error: query.error ? toAppError(query.error) : null,
        refetch: query.refetch,
    }
}

/**
 * 为尚未出现在已加载目录页中的打开页签按 projectId 补查单项目详情，
 * 保障跨项目搜索打开的页签也能正确识别名称与归档只读状态。
 */
export function useProjectDetails(projectIds: readonly string[]) {
    const uniqueIds = useMemo(
        () => [...new Set(projectIds.filter(Boolean))],
        [projectIds],
    )

    const results = useQueries({
        queries: uniqueIds.map((projectId) => ({
            queryKey: projectCatalogKeys.detail(projectId),
            queryFn: ({ signal }: { signal: AbortSignal }) => withSignal(signal, getProject(projectId)),
        })),
    })

    return useMemo(() => {
        const projectsById = new Map<string, Project>()
        for (let index = 0; index < uniqueIds.length; index++) {
            const id = uniqueIds[index]
            const result = results[index]
            if (result?.data) {
                projectsById.set(id, result.data)
            }
        }
        return projectsById
    }, [results, uniqueIds])
}

/**
 * 基于 TanStack Query 的项目目录与写操作管理器：
 * - useInfiniteQuery 维护项目首屏与按需续页，单项目损坏条目独立隔离；
 * - useMutation 管理创建、编辑（含归档/恢复启用）与级联删除，部分删除失败时刷新剩余数据且绝不自动关页。
 */
export function useProjectData(): ProjectDataController {
    const queryClient = useQueryClient()
    const [mutationError, setMutationError] = useState<AppError | null>(null)
    const [deletingProjectIds, setDeletingProjectIds] = useState<ReadonlySet<string>>(() => new Set())
    const [updatingProjectIds, setUpdatingProjectIds] = useState<ReadonlySet<string>>(() => new Set())
    const deletingRef = useRef(new Set<string>())
    const updatingRef = useRef(new Set<string>())

    const setProjectDeleting = useCallback((projectId: string, deleting: boolean) => {
        if (deleting) deletingRef.current.add(projectId)
        else deletingRef.current.delete(projectId)
        setDeletingProjectIds(new Set(deletingRef.current))
    }, [])

    const setProjectUpdating = useCallback((projectId: string, updating: boolean) => {
        if (updating) updatingRef.current.add(projectId)
        else updatingRef.current.delete(projectId)
        setUpdatingProjectIds(new Set(updatingRef.current))
    }, [])

    const projectsQuery = useInfiniteQuery<
        ProjectList,
        Error,
        InfiniteData<ProjectList, PageCursor | undefined>,
        typeof projectCatalogKeys.list,
        PageCursor | undefined
    >({
        queryKey: projectCatalogKeys.list,
        initialPageParam: undefined,
        queryFn: ({ pageParam, signal }) => withSignal(signal, listProjects(pageParam)),
        getNextPageParam: (lastPage) => lastPage.next ?? undefined,
    })

    const { projects, invalidProjects } = useMemo(
        () => flattenProjectPages(projectsQuery.data?.pages),
        [projectsQuery.data?.pages],
    )

    const createMutation = useMutation({
        mutationFn: (req: CreateProjectRequest) => createProjectApi(req),
        onSuccess: (created) => {
            queryClient.setQueryData(projectCatalogKeys.detail(created.id), created)
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list })
        },
    })

    const editMutation = useMutation({
        mutationFn: ({ projectId, req }: { projectId: string; req: UpdateProjectRequest }) =>
            updateProjectApi(projectId, req),
        onSuccess: async (updated) => {
            await queryClient.cancelQueries({ queryKey: projectCatalogKeys.detail(updated.id) })
            queryClient.setQueryData(projectCatalogKeys.detail(updated.id), updated)
            patchProjectInListCache(queryClient, updated)
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list })
        },
    })

    const deleteMutation = useMutation({
        mutationFn: (projectId: string) => deleteProjectApi(projectId),
        onSuccess: (_, projectId) => {
            removeProjectFromListCache(queryClient, projectId)
            queryClient.removeQueries({ queryKey: projectCatalogKeys.detail(projectId), exact: true })
            queryClient.removeQueries({ queryKey: sessionCatalogKeys.project(projectId), exact: true })
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list })
            invalidateSessionCatalog(queryClient, projectId)
        },
        onError: (reason, projectId) => {
            setMutationError(toAppError(reason))
            // 部分删除失败时项目可能已切换为归档且仅残留未删会话，刷新目录与详情供重试。
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.list })
            void queryClient.invalidateQueries({ queryKey: projectCatalogKeys.detail(projectId) })
            invalidateSessionCatalog(queryClient, projectId)
        },
    })

    const { hasNextPage, isFetchingNextPage, fetchNextPage, refetch } = projectsQuery
    const { mutateAsync: createAsync } = createMutation
    const { mutateAsync: editAsync } = editMutation
    const { mutateAsync: deleteAsync } = deleteMutation

    const loadMore = useCallback(async () => {
        if (!hasNextPage || isFetchingNextPage) return
        await fetchNextPage({ cancelRefetch: false })
    }, [fetchNextPage, hasNextPage, isFetchingNextPage])

    const refreshProjects = useCallback(async () => {
        setMutationError(null)
        await refetch()
    }, [refetch])

    const createProject = useCallback(async (req: CreateProjectRequest): Promise<Project> => {
        setMutationError(null)
        return createAsync(req)
    }, [createAsync])

    const editProject = useCallback(async (
        projectId: string,
        req: UpdateProjectRequest,
    ): Promise<Project> => {
        if (!projectId || deletingRef.current.has(projectId) || updatingRef.current.has(projectId)) {
            throw new AppError('request.conflict', {
                resource: 'project',
                reason: deletingRef.current.has(projectId) ? 'deleting' : 'project_busy',
            })
        }
        setProjectUpdating(projectId, true)
        setMutationError(null)
        try {
            return await editAsync({ projectId, req })
        } finally {
            setProjectUpdating(projectId, false)
        }
    }, [editAsync, setProjectUpdating])

    const restoreProject = useCallback(async (projectId: string): Promise<boolean> => {
        if (!projectId || deletingRef.current.has(projectId) || updatingRef.current.has(projectId)) {
            return false
        }
        setProjectUpdating(projectId, true)
        setMutationError(null)
        try {
            await editAsync({ projectId, req: { state: ProjectState.ProjectActive } })
            return true
        } catch (reason) {
            setMutationError(toAppError(reason))
            return false
        } finally {
            setProjectUpdating(projectId, false)
        }
    }, [editAsync, setProjectUpdating])

    const removeProject = useCallback(async (projectId: string): Promise<boolean> => {
        if (!projectId || deletingRef.current.has(projectId) || updatingRef.current.has(projectId)) {
            return false
        }
        setProjectDeleting(projectId, true)
        setMutationError(null)
        try {
            await deleteAsync(projectId)
            return true
        } catch {
            return false
        } finally {
            setProjectDeleting(projectId, false)
        }
    }, [deleteAsync, setProjectDeleting])

    const clearError = useCallback(() => setMutationError(null), [])

    const queryError = projectsQuery.error ? toAppError(projectsQuery.error) : null

    return {
        projects,
        invalidProjects,
        loading: projectsQuery.isLoading,
        refreshing: projectsQuery.isFetching && !projectsQuery.isFetchingNextPage,
        loaded: projectsQuery.data !== undefined,
        hasMore: Boolean(projectsQuery.hasNextPage),
        loadingMore: projectsQuery.isFetchingNextPage,
        creating: createMutation.isPending,
        error: mutationError ?? queryError,
        deletingProjectIds,
        updatingProjectIds,
        loadMore,
        refreshProjects,
        createProject,
        editProject,
        restoreProject,
        removeProject,
        clearError,
    }
}
