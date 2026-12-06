import { useCallback, useEffect, useRef, useState } from 'react'
import {
    createSession,
    deleteSession as deleteSessionApi,
    revealSessionMainLog,
    updateSession,
    type AppError,
    type ApprovalMode,
    type Session,
} from '../../api'
import { toAppError } from '../../shared/errors'

export type SessionCommandDeps = {
    onSessionCreated: (session: Session) => Promise<void> | void
    onSessionDeleted: (sessionId: string) => Promise<void> | void
    onSessionRenamed: (session: Session) => void
}

export type SessionCommands = {
    busy: boolean
    error: AppError | null
    clearError: () => void
    createNewSession: (projectId: string, title?: string) => Promise<Session | null>
    renameSession: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<Session | null>
    setSessionApprovalMode: (projectId: string, sessionId: string, mode: ApprovalMode | null) => Promise<Session | null>
    deleteSession: (projectId: string, sessionId: string) => Promise<boolean>
    revealSessionLog: (sessionId: string) => Promise<boolean>
}

/** 封装会话新建、带 expectedTitle 条件改名、审批模式覆盖、删除与定位主日志。 */
export function useSessionCommands({
    onSessionCreated,
    onSessionDeleted,
    onSessionRenamed,
}: SessionCommandDeps): SessionCommands {
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState<AppError | null>(null)
    const pendingRef = useRef(false)
    const mountedRef = useRef(true)

    useEffect(() => {
        mountedRef.current = true
        return () => { mountedRef.current = false }
    }, [])

    const clearError = useCallback(() => setError(null), [])

    const createNewSession = useCallback(async (projectId: string, title = ''): Promise<Session | null> => {
        if (pendingRef.current || !projectId) return null
        pendingRef.current = true
        setBusy(true)
        setError(null)
        try {
            const created = await createSession(projectId, title)
            await onSessionCreated(created)
            return created
        } catch (reason) {
            if (mountedRef.current) setError(toAppError(reason))
            return null
        } finally {
            pendingRef.current = false
            if (mountedRef.current) setBusy(false)
        }
    }, [onSessionCreated])

    const renameSession = useCallback(async (
        projectId: string,
        sessionId: string,
        expectedTitle: string,
        nextTitle: string,
    ): Promise<Session | null> => {
        if (pendingRef.current || !projectId || !sessionId) return null
        pendingRef.current = true
        setBusy(true)
        setError(null)
        try {
            const updated = await updateSession(projectId, sessionId, {
                expectedTitle,
                title: nextTitle,
            })
            onSessionRenamed(updated)
            return updated
        } catch (reason) {
            if (mountedRef.current) setError(toAppError(reason))
            return null
        } finally {
            pendingRef.current = false
            if (mountedRef.current) setBusy(false)
        }
    }, [onSessionRenamed])

    const setSessionApprovalMode = useCallback(async (
        projectId: string,
        sessionId: string,
        mode: ApprovalMode | null,
    ): Promise<Session | null> => {
        if (!projectId || !sessionId) return null
        setError(null)
        try {
            return await updateSession(projectId, sessionId, {
                setApprovalMode: true,
                approvalMode: mode,
            })
        } catch (reason) {
            const appErr = toAppError(reason)
            if (mountedRef.current) setError(appErr)
            throw appErr
        }
    }, [])

    const deleteSession = useCallback(async (projectId: string, sessionId: string): Promise<boolean> => {
        if (pendingRef.current || !projectId || !sessionId) return false
        pendingRef.current = true
        setBusy(true)
        setError(null)
        try {
            await deleteSessionApi(projectId, sessionId)
            await onSessionDeleted(sessionId)
            return true
        } catch (reason) {
            if (mountedRef.current) setError(toAppError(reason))
            return false
        } finally {
            pendingRef.current = false
            if (mountedRef.current) setBusy(false)
        }
    }, [onSessionDeleted])

    const revealSessionLog = useCallback(async (sessionId: string): Promise<boolean> => {
        if (!sessionId) return false
        setError(null)
        try {
            await revealSessionMainLog(sessionId)
            return true
        } catch (reason) {
            if (mountedRef.current) setError(toAppError(reason))
            return false
        }
    }, [])

    return {
        busy,
        error,
        clearError,
        createNewSession,
        renameSession,
        setSessionApprovalMode,
        deleteSession,
        revealSessionLog,
    }
}
