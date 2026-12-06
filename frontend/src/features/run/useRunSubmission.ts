import { useCallback, useEffect, useRef, useState } from 'react'
import { AppError, submitUserInput, type ModelChoice } from '../../api'
import { toAppError } from '../../shared/errors'
import type { SessionStore } from '../session/sessionStore'

export type RunSubmissionOptions = {
    disabled?: boolean
}

export type RunSubmissionController = {
    submitting: boolean
    error: AppError | null
    clearError: () => void
    submit: (modelChoice: ModelChoice | null) => Promise<boolean>
}

/**
 * 任务提交控制：
 * - 同步 ref 锁防连点重复 RPC；
 * - 提交成功后立即经 store.acceptRunStart 采纳 runId 消除事件空窗并清空草稿；
 * - 忙态（agent.executing）或任何提交失败均 100% 保留草稿。
 */
export function useRunSubmission(
    store: SessionStore,
    options: RunSubmissionOptions = {},
): RunSubmissionController {
    const [submitting, setSubmitting] = useState(false)
    const [error, setError] = useState<AppError | null>(null)
    const pendingRef = useRef(false)
    const generationRef = useRef(0)

    useEffect(() => () => {
        generationRef.current += 1
    }, [])

    const clearError = useCallback(() => setError(null), [])

    const submit = useCallback(async (modelChoice: ModelChoice | null): Promise<boolean> => {
        if (options.disabled || pendingRef.current) return false
        const snapshot = store.getData()
        const text = snapshot.draft
        if (!text.trim()) return false

        const primaryAgent = snapshot.agentsById[snapshot.primaryAgentId]
        if (primaryAgent?.run.activeRunId) {
            setError(new AppError('agent.executing'))
            return false
        }
        if (!modelChoice?.providerId || !modelChoice?.modelId) {
            setError(new AppError('model.not_configured'))
            return false
        }

        pendingRef.current = true
        const request = ++generationRef.current
        setSubmitting(true)
        setError(null)
        try {
            const started = await submitUserInput({
                sessionId: store.sessionId,
                text,
                model: modelChoice,
            })
            if (generationRef.current !== request) return false
            store.acceptRunStart(snapshot.primaryAgentId, started.runId, started.startedAt)
            store.setDraft('')
            return true
        } catch (reason) {
            if (generationRef.current === request) {
                setError(toAppError(reason))
            }
            return false
        } finally {
            pendingRef.current = false
            if (generationRef.current === request) {
                setSubmitting(false)
            }
        }
    }, [options.disabled, store])

    return { submitting, error, clearError, submit }
}
