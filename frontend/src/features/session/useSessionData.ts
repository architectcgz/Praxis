import { useCallback, useEffect, useEffectEvent, useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { closeSession, openSession, subscribeSessionEvents, type SessionEvent } from '../../api'
import { toAppError } from '../../shared/errors'
import {
    clearSession, initializeSession, receiveSessionEvent, sessionKeys, type SessionAddress,
} from './sessionQueries'

/** 冷开有登记副作用。先订阅再开，Strict Mode 重连复用在途操作，不把打开当成可重取的查询。 */
export function useSessionData(addr: SessionAddress, selectedId: string, observe: (event: SessionEvent) => void) {
    const client = useQueryClient()
    const opening = useRef<Promise<void> | null>(null)
    const buffer = useRef<SessionEvent[] | null>([])
    const { projectId, sessionId } = addr
    const receive = useEffectEvent((event: SessionEvent) => {
        if (buffer.current) {
            buffer.current.push(event)
            return
        }
        receiveSessionEvent(client, event, selectedId)
        observe(event)
    })
    const { mutateAsync: open, error: openError, isPending, isIdle } = useMutation({
        mutationKey: sessionKeys.opening(addr),
        mutationFn: async () => {
            const opened = await openSession(projectId, sessionId)
            initializeSession(client, addr, opened)
            const queued = buffer.current ?? []
            buffer.current = null
            for (const event of queued) receiveSessionEvent(client, event, opened.primaryAgentId)
        },
    })
    const reload = useCallback(() => {
        if (opening.current) return opening.current
        buffer.current = []
        // 错误由 Mutation 状态展示，关闭方只等待登记结束，无须重复处理打开错误。
        opening.current = open().catch(() => {}).finally(() => { opening.current = null })
        return opening.current
    }, [open])
    useEffect(() => {
        const unsubscribe = subscribeSessionEvents(projectId, sessionId, (event) => receive(event))
        if (client.getQueryData(sessionKeys.snapshot(addr))) buffer.current = null
        else void reload()
        return unsubscribe
    }, [client, addr, projectId, sessionId, reload])

    const { mutateAsync: close, error: closeError, isPending: closing, reset } = useMutation({
        mutationFn: async () => {
            // 关闭不能越过尚未登记的冷开，否则后端会按未打开成功返回并遗留实例。
            await opening.current
            await closeSession(projectId, sessionId)
            clearSession(client, projectId, sessionId)
        },
    })
    const releaseSession = useCallback(() => close().then(() => true, () => false), [close])
    const error = closeError ?? openError
    return {
        loading: isPending || isIdle, error: error ? toAppError(error) : null,
        reload, closing, releaseSession, reset,
    }
}
