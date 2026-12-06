import { useCallback, useEffect, useRef, useState } from 'react'
import { closeSession, openSession, subscribeSessionEvents, type AppError, type OpenedSession } from '../../api'
import { toAppError } from '../../shared/errors'
import type { SessionStore } from './sessionStore'

export type SessionDataController = {
    loading: boolean
    error: AppError | null
    closing: boolean
    reload: () => Promise<void>
    releaseSession: () => Promise<boolean>
}

/**
 * 编排单会话完整生命周期：
 * 先经去重单通道订阅 -> beginLoad 开启事件缓冲 -> openSession 冷加载 -> initialize 装载并重放缓冲 -> 卸载退订。
 */
export function useSessionData(store: SessionStore): SessionDataController {
    const [loading, setLoading] = useState(true)
    const [error, setError] = useState<AppError | null>(null)
    const [closing, setClosing] = useState(false)
    const requestRef = useRef(0)
    const pendingOpenRef = useRef<Promise<OpenedSession> | null>(null)

    const loadSession = useCallback(async () => {
        const requestId = ++requestRef.current
        store.beginLoad()
        setLoading(true)
        setError(null)
        try {
            const pending = openSession(store.sessionId)
            pendingOpenRef.current = pending
            const opened = await pending
            if (requestRef.current === requestId) {
                store.initialize(opened)
            }
        } catch (reason) {
            if (requestRef.current === requestId) {
                const appErr = toAppError(reason)
                store.failLoad(appErr)
                setError(appErr)
            }
        } finally {
            if (requestRef.current === requestId) {
                setLoading(false)
            }
        }
    }, [store])

    useEffect(() => {
        const unsubscribe = subscribeSessionEvents(store.sessionId, store.receive)
        void loadSession()
        return () => {
            requestRef.current += 1
            unsubscribe()
        }
    }, [store, loadSession])

    const releaseSession = useCallback(async (): Promise<boolean> => {
        setClosing(true)
        try {
            await pendingOpenRef.current?.catch(() => undefined)
            await closeSession(store.sessionId)
            return true
        } catch (reason) {
            setError(toAppError(reason))
            return false
        } finally {
            setClosing(false)
        }
    }, [store])

    return {
        loading,
        error,
        closing,
        reload: loadSession,
        releaseSession,
    }
}
