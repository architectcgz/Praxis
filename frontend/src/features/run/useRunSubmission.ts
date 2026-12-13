import { useCallback, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { AppError, failureToAppError, submitUserInput, type ModelChoice, type SessionEvent } from '../../api'
import { toAppError } from '../../shared/errors'
import type { SessionAddress } from '../session/sessionQueries'
import type { RunControlController } from './useRunControl'

type Submission = {
    revision: number
    runId?: string
    stopRequested: boolean
    saved: Set<string>
    ended: Map<string, AppError | null>
}

/** 只协调本次提交与草稿版本，不用 RPC 的完成状态代替运行状态。 */
export function useRunSubmission(
    addr: SessionAddress, agentId: string, activeRunId: string | undefined,
    disabled: boolean, stop: RunControlController['stop'],
) {
    const { mutateAsync } = useMutation({ mutationFn: submitUserInput })
    const [draft, setText] = useState('')
    const [submissionRevision, setSubmissionRevision] = useState(0)
    const [error, setError] = useState<AppError | null>(null)
    const [submitting, setSubmitting] = useState(false)
    const [stopping, setStopping] = useState(false)
    const revision = useRef(0)
    const pending = useRef<Submission | null>(null)
    const setDraft = useCallback((value: string) => {
        revision.current++
        setText(value)
    }, [])
    const clearError = useCallback(() => setError(null), [])

    function finish(reason: AppError | null) {
        pending.current = null
        setSubmitting(false)
        setStopping(false)
        setError(reason?.code === 'request_canceled' ? null : reason)
    }

    function reconcile(request: Submission) {
        const { runId } = request
        if (!runId) return
        if (request.saved.delete(runId)) {
            if (revision.current === request.revision) setDraft('')
            setSubmissionRevision((value) => value + 1)
        }
        if (request.ended.has(runId)) finish(request.ended.get(runId) ?? null)
    }

    function observe(event: SessionEvent) {
        const request = pending.current
        if (!request || !('agentId' in event) || event.agentId !== agentId) return
        if (request.runId && request.runId !== event.runId) return
        if (event.kind === 'history_appended') {
            if (!event.runId) return
            if (!event.data.entries.some((entry) => entry.kind === 'message' && entry.role === 'user')) return
            request.saved.add(event.runId)
        } else if (event.kind === 'run_not_started') {
            request.ended.set(event.runId, failureToAppError(event.data.error))
        } else if (event.kind === 'run_ended' || event.kind === 'run_exited_uncommitted') {
            request.ended.set(event.runId, null)
        } else return
        reconcile(request)
    }

    async function stopMain() {
        const request = pending.current
        if (!request) {
            if (activeRunId) await stop(agentId, activeRunId)
            return
        }
        if (request.stopRequested) return
        request.stopRequested = true
        setStopping(true)
        if (request.runId) await stopAccepted(request, request.runId)
    }

    async function stopAccepted(request: Submission, runId: string) {
        if (!await stop(agentId, runId) && pending.current === request) {
            request.stopRequested = false
            setStopping(false)
        }
    }

    async function submit(model: ModelChoice | null) {
        if (disabled || !draft.trim()) return
        if (activeRunId || pending.current) {
            setError(new AppError('agent.executing'))
            return
        }
        if (!model?.providerId || !model.modelId) {
            setError(new AppError('model.not_configured'))
            return
        }
        const request: Submission = {
            revision: revision.current, stopRequested: false, saved: new Set(), ended: new Map(),
        }
        pending.current = request
        setSubmitting(true)
        setError(null)
        try {
            const { runId } = await mutateAsync({ ...addr, prompt: draft, model })
            request.runId = runId
            reconcile(request)
            if (pending.current === request && request.stopRequested) await stopAccepted(request, runId)
        } catch (reason) {
            if (pending.current === request) finish(toAppError(reason))
        }
    }
    return { draft, setDraft, submissionRevision, observe, submitting, stopping, error, clearError, submit, stopMain }
}
