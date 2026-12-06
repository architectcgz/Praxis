import { useCallback, useEffect, useRef, useState } from 'react'
import { searchSessions, type AppError, type Session } from '../../api'
import { toAppError } from '../../shared/errors'

export type SessionCatalogController = {
    sessions: Session[]
    loading: boolean
    loaded: boolean
    error: AppError | null
    refreshSessions: (query?: string) => Promise<Session[] | undefined>
    updateSessionTitle: (sessionId: string, title: string, updatedAt?: string) => void
    removeProjectSessions: (projectId: string) => void
    removeSession: (sessionId: string) => void
    clearError: () => void
}

/** 全局会话目录与检索 Hook：只查 SQLite 元数据，不展开历史正文，使用请求代次 ref 防过期覆盖。 */
export function useSessionCatalog(): SessionCatalogController {
    const [sessions, setSessions] = useState<Session[]>([])
    const [loading, setLoading] = useState(false)
    const [loaded, setLoaded] = useState(false)
    const [error, setError] = useState<AppError | null>(null)
    const requestRef = useRef(0)

    const refreshSessions = useCallback(async (query = ''): Promise<Session[] | undefined> => {
        const current = ++requestRef.current
        setLoading(true)
        try {
            const values = await searchSessions(query)
            if (requestRef.current !== current) return undefined
            const sorted = Array.from(values).sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt))
            setSessions(sorted)
            setError(null)
            setLoaded(true)
            return sorted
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

    const updateSessionTitle = useCallback((sessionId: string, title: string, updatedAt?: string) => {
        setSessions((current) => {
            if (!current.some((item) => item.id === sessionId)) return current
            const next = current.map((item): Session => (
                item.id === sessionId
                    ? {
                        id: item.id,
                        projectId: item.projectId,
                        title,
                        state: item.state,
                        approvalMode: item.approvalMode,
                        createdAt: item.createdAt,
                        updatedAt: updatedAt ?? item.updatedAt,
                    }
                    : item
            ))
            if (updatedAt) {
                next.sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt))
            }
            return next
        })
    }, [])

    const removeProjectSessions = useCallback((projectId: string) => {
        setSessions((current) => current.filter((item) => item.projectId !== projectId))
    }, [])

    const removeSession = useCallback((sessionId: string) => {
        setSessions((current) => current.filter((item) => item.id !== sessionId))
    }, [])

    const clearError = useCallback(() => setError(null), [])

    useEffect(() => () => {
        requestRef.current += 1
    }, [])

    return {
        sessions,
        loading,
        loaded,
        error,
        refreshSessions,
        updateSessionTitle,
        removeProjectSessions,
        removeSession,
        clearError,
    }
}
