import { useCallback, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
    closeSession as closeSessionApi,
    createSession as createSessionApi,
    deleteSession as deleteSessionApi,
    renameSession as renameSessionApi,
    revealSessionMainLog,
    AppError,
    type Session,
} from '../../api'
import { toAppError } from '../../shared/errors'
import { clearSession, sessionKeys, type SessionAddress } from './sessionQueries'
import { invalidateSessionCatalog, removeSessionFromCache } from './useSessionCatalog'

type RenameSessionInput = SessionAddress & {
    expectedTitle: string
    title: string
}

export type SessionCommandDeps = {
    onSessionCreated: (session: Session) => void
    onSessionDeleted: (projectId: string, sessionId: string) => void
}

/**
 * 会话目录写操作集合（TanStack Query useMutation）：
 * - 改名只提交双坐标条件写，标题实时同步交由目录与页签各自订阅事件，成功后再失效受影响页重排；
 * - 删除按 sessionId 维护独立 deletingSessionIds，与关页互斥，成功后同步调用 clearSession 清页签缓存。
 */
export function useSessionCommands({ onSessionCreated, onSessionDeleted }: SessionCommandDeps) {
    const queryClient = useQueryClient()
    const [error, setError] = useState<AppError | null>(null)
    const [deletingSessionIds, setDeletingSessionIds] = useState<ReadonlySet<string>>(() => new Set())
    const deletingRef = useRef(new Set<string>())

    const clearError = useCallback(() => setError(null), [])

    const setSessionDeleting = useCallback((sessionId: string, deleting: boolean) => {
        if (deleting) deletingRef.current.add(sessionId)
        else deletingRef.current.delete(sessionId)
        setDeletingSessionIds(new Set(deletingRef.current))
    }, [])

    const createMutation = useMutation({
        mutationFn: (projectId: string) => createSessionApi(projectId),
        onSuccess: (created) => {
            invalidateSessionCatalog(queryClient, created.projectId)
            onSessionCreated(created)
        },
        onError: (reason) => {
            setError(toAppError(reason))
        },
    })

    const renameMutation = useMutation({
        mutationFn: ({ projectId, sessionId, expectedTitle, title }: RenameSessionInput) =>
            renameSessionApi(projectId, sessionId, expectedTitle, title),
        onError: (reason) => {
            setError(toAppError(reason))
        },
    })

    const deleteMutation = useMutation({
        mutationFn: (address: SessionAddress) => {
            // 后端登记完成与冷开回执送达之间，仍不能允许删除先清缓存、迟到回执再写回。
            if (queryClient.isMutating({ mutationKey: sessionKeys.opening(address) })) {
                throw new AppError('request.conflict', { reason: 'opening' })
            }
            return deleteSessionApi(address.projectId, address.sessionId)
        },
        onSuccess: (_, { projectId, sessionId }) => {
            clearSession(queryClient, projectId, sessionId)
            removeSessionFromCache(queryClient, projectId, sessionId)
            invalidateSessionCatalog(queryClient, projectId)
            onSessionDeleted(projectId, sessionId)
        },
        onError: (reason, { projectId }) => {
            setError(toAppError(reason))
            // 失败时刷新真实目录，不假设会话仍存在或已删除。
            invalidateSessionCatalog(queryClient, projectId)
        },
    })

    const closeFallbackMutation = useMutation({
        mutationFn: ({ projectId, sessionId }: SessionAddress) =>
            closeSessionApi(projectId, sessionId),
        onSuccess: (_, { projectId, sessionId }) => {
            clearSession(queryClient, projectId, sessionId)
        },
        onError: (reason) => {
            setError(toAppError(reason))
        },
    })

    const revealMutation = useMutation({
        mutationFn: ({ projectId, sessionId }: SessionAddress) =>
            revealSessionMainLog(projectId, sessionId),
        onError: (reason) => {
            setError(toAppError(reason))
        },
    })

    const { mutateAsync: createAsync, isPending: creating } = createMutation
    const { mutateAsync: renameAsync, isPending: renaming } = renameMutation
    const { mutateAsync: deleteAsync } = deleteMutation
    const { mutateAsync: closeFallbackAsync } = closeFallbackMutation
    const { mutateAsync: revealAsync, isPending: revealing } = revealMutation

    const createNewSession = useCallback(async (projectId: string): Promise<boolean> => {
        if (!projectId) return false
        setError(null)
        try {
            await createAsync(projectId)
            return true
        } catch {
            return false
        }
    }, [createAsync])

    const renameSession = useCallback(async (
        projectId: string,
        sessionId: string,
        expectedTitle: string,
        title: string,
    ): Promise<boolean> => {
        if (!projectId || !sessionId || deletingRef.current.has(sessionId)) return false
        setError(null)
        try {
            await renameAsync({ projectId, sessionId, expectedTitle, title })
            return true
        } catch {
            return false
        }
    }, [renameAsync])

    const deleteSession = useCallback(async (projectId: string, sessionId: string): Promise<boolean> => {
        if (!projectId || !sessionId || deletingRef.current.has(sessionId)) return false
        setSessionDeleting(sessionId, true)
        setError(null)
        try {
            await deleteAsync({ projectId, sessionId })
            return true
        } catch {
            return false
        } finally {
            setSessionDeleting(sessionId, false)
        }
    }, [deleteAsync, setSessionDeleting])

    /** 当目标页签尚未上报 SessionPageControls 或渲染崩溃时，直接走后端关页兜底并清缓存。 */
    const closeSessionFallback = useCallback(async (
        projectId: string,
        sessionId: string,
    ): Promise<boolean> => {
        if (!projectId || !sessionId) return false
        setError(null)
        try {
            await closeFallbackAsync({ projectId, sessionId })
            return true
        } catch {
            return false
        }
    }, [closeFallbackAsync])

    const revealSessionLog = useCallback(async (projectId: string, sessionId: string): Promise<boolean> => {
        if (!projectId || !sessionId) return false
        setError(null)
        try {
            await revealAsync({ projectId, sessionId })
            return true
        } catch {
            return false
        }
    }, [revealAsync])

    const isSessionDeleting = useCallback(
        (sessionId: string) => deletingRef.current.has(sessionId),
        [],
    )

    return {
        busy: creating || renaming || revealing,
        deletingSessionIds,
        isSessionDeleting,
        error,
        clearError,
        createNewSession,
        renameSession,
        deleteSession,
        closeSessionFallback,
        revealSessionLog,
    }
}
