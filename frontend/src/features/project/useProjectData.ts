import { useCallback, useEffect, useRef, useState } from 'react'
import {
    deleteProject as deleteProjectApi,
    listProjects,
    updateProject as updateProjectApi,
    type AppError,
    type InvalidProjectEntry,
    type Project,
    type UpdateProjectRequest,
} from '../../api'
import { toAppError } from '../../shared/errors'

export type ProjectDataController = {
    projects: Project[]
    invalidProjects: InvalidProjectEntry[]
    loading: boolean
    loaded: boolean
    error: AppError | null
    deletingProjectIds: ReadonlySet<string>
    refreshProjects: () => Promise<Project[] | undefined>
    editProject: (projectId: string, req: UpdateProjectRequest) => Promise<Project>
    removeProject: (projectId: string) => Promise<boolean>
    clearError: () => void
}

/**
 * 管理项目目录、单项目损坏清单、编辑更新与级联删除：
 * - 刷新保留既有成功结果（非破坏性刷新），过期响应按请求代次丢弃；
 * - 删除期间通过 deletingProjectIds 禁止该项目及其下会话的并发交互。
 */
export function useProjectData(): ProjectDataController {
    const [projects, setProjects] = useState<Project[]>([])
    const [invalidProjects, setInvalidProjects] = useState<InvalidProjectEntry[]>([])
    const [loading, setLoading] = useState(false)
    const [loaded, setLoaded] = useState(false)
    const [error, setError] = useState<AppError | null>(null)
    const [deletingProjectIds, setDeletingProjectIds] = useState<ReadonlySet<string>>(() => new Set())
    const deletingRef = useRef(new Set<string>())
    const requestRef = useRef(0)
    const mountedRef = useRef(true)

    useEffect(() => {
        mountedRef.current = true
        return () => {
            mountedRef.current = false
            requestRef.current += 1
        }
    }, [])

    const refreshProjects = useCallback(async (): Promise<Project[] | undefined> => {
        const current = ++requestRef.current
        setLoading(true)
        try {
            const list = await listProjects()
            if (requestRef.current !== current) return undefined
            setProjects(list.projects)
            setInvalidProjects(list.invalid)
            setError(null)
            setLoaded(true)
            return list.projects
        } catch (reason) {
            if (requestRef.current === current) {
                setError(toAppError(reason))
                setLoaded(true)
            }
            throw reason
        } finally {
            if (requestRef.current === current) {
                setLoading(false)
            }
        }
    }, [])

    const editProject = useCallback(async (projectId: string, req: UpdateProjectRequest): Promise<Project> => {
        const updated = await updateProjectApi(projectId, req)
        if (mountedRef.current) {
            setProjects((current) => current.map((item) => (item.id === updated.id ? updated : item)))
        }
        return updated
    }, [])

    const removeProject = useCallback(async (projectId: string): Promise<boolean> => {
        if (!projectId || deletingRef.current.has(projectId)) return false
        deletingRef.current.add(projectId)
        setDeletingProjectIds(new Set(deletingRef.current))
        setError(null)
        try {
            await deleteProjectApi(projectId)
            if (mountedRef.current) {
                setProjects((current) => current.filter((item) => item.id !== projectId))
            }
            return true
        } catch (reason) {
            if (mountedRef.current) {
                setError(toAppError(reason))
            }
            return false
        } finally {
            deletingRef.current.delete(projectId)
            if (mountedRef.current) {
                setDeletingProjectIds(new Set(deletingRef.current))
            }
        }
    }, [])

    const clearError = useCallback(() => setError(null), [])

    return {
        projects,
        invalidProjects,
        loading,
        loaded,
        error,
        deletingProjectIds,
        refreshProjects,
        editProject,
        removeProject,
        clearError,
    }
}
