import { useCallback, useEffect, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { stopRun, type AppError } from '../../api'
import { toAppError } from '../../shared/errors'

export type RunControlController = {
    stoppingAgentIds: ReadonlySet<string>
    error: AppError | null
    clearError: () => void
    stop: (agentId: string, runId: string | undefined) => Promise<boolean>
    isStopping: (agentId: string) => boolean
}

/** 按 (sessionId, agentId, runId) 精确发起主停或独立停子，维护单 Agent 维度的防连点标记。 */
export function useRunControl(projectId: string, sessionId: string): RunControlController {
    const [stoppingAgentIds, setStoppingAgentIds] = useState<ReadonlySet<string>>(() => new Set())
    const [error, setError] = useState<AppError | null>(null)
    const pendingRef = useRef(new Set<string>())
    const mountedRef = useRef(true)
    const { mutateAsync } = useMutation({
        mutationFn: ({ agentId, runId }: { agentId: string; runId: string }) =>
            stopRun(projectId, sessionId, agentId, runId),
    })

    useEffect(() => {
        mountedRef.current = true
        const pending = pendingRef.current
        return () => {
            mountedRef.current = false
            pending.clear()
        }
    }, [projectId, sessionId])

    const clearError = useCallback(() => setError(null), [])

    const stop = useCallback(async (agentId: string, runId: string | undefined): Promise<boolean> => {
        if (!agentId || !runId || pendingRef.current.has(agentId)) return false
        pendingRef.current.add(agentId)
        setStoppingAgentIds(new Set(pendingRef.current))
        setError(null)
        try {
            await mutateAsync({ agentId, runId })
            return true
        } catch (reason) {
            if (mountedRef.current) {
                setError(toAppError(reason))
            }
            return false
        } finally {
            pendingRef.current.delete(agentId)
            if (mountedRef.current) {
                setStoppingAgentIds(new Set(pendingRef.current))
            }
        }
    }, [mutateAsync])

    const isStopping = useCallback((agentId: string) => stoppingAgentIds.has(agentId), [stoppingAgentIds])

    return { stoppingAgentIds, error, clearError, stop, isStopping }
}
