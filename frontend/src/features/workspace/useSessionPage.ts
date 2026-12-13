import { useCallback, useEffect, useMemo, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { setSessionApprovalMode, type ApprovalMode, type ModelCatalog, type ModelChoice } from '../../api'
import { useAgentData } from '../agent/useAgentData'
import { useAgentTaskInput } from '../agent/useAgentTaskInput'
import { useRunControl } from '../run/useRunControl'
import { useRunSubmission } from '../run/useRunSubmission'
import { useSessionData } from '../session/useSessionData'
import { useWorkspaceCommands } from './useWorkspaceCommands'

export type SessionPageOptions = {
    sessionID: string
    projectID: string
    catalog: ModelCatalog | null
    disabled: boolean
    createNewSession: (projectID: string) => Promise<boolean>
}

export type SubagentProgressSummary = {
    total: number
    done: number
    live: number
    failed: number
}

export type SessionOperationFeedback =
    | { kind: 'error'; message: string }
    | { kind: 'notice'; message: string }

/** 将子 Hook 产出的最新错误或成功提示一次性归入页签单一反馈态，并清空来源槽位以避免陈旧结果遮蔽。 */
function useIngestFeedback(
    message: string,
    kind: SessionOperationFeedback['kind'],
    onIngest: (next: SessionOperationFeedback) => void,
    clearSource: () => void,
) {
    useEffect(() => {
        if (!message) return
        onIngest({ kind, message })
        clearSource()
    }, [clearSource, kind, message, onIngest])
}

/** 每个页签独立持有草稿、模型选择与单一操作反馈态，服务端数据只从双坐标缓存读取。 */
export function useSessionPage({
    sessionID,
    projectID,
    catalog,
    disabled,
    createNewSession,
}: SessionPageOptions) {
    const address = useMemo(() => ({ projectId: projectID, sessionId: sessionID }), [projectID, sessionID])
    const agent = useAgentData(address)
    const runControl = useRunControl(projectID, sessionID)
    const runSubmission = useRunSubmission(
        address, agent.primaryAgentId, agent.primaryAgent?.run.activeRunId, disabled, runControl.stop,
    )
    const sessionData = useSessionData(address, agent.selectedAgentId, runSubmission.observe)
    const [model, setModel] = useState<ModelChoice | null>(null)
    const [feedback, setFeedback] = useState<SessionOperationFeedback | null>(null)
    const taskInput = useAgentTaskInput(catalog, runSubmission.draft, model, runSubmission.setDraft, setModel)

    const effectiveProjectID = agent.session?.projectId || projectID
    const commands = useWorkspaceCommands({
        projectID: effectiveProjectID,
        sessionID,
        modelChoice: taskInput.modelChoice,
        createNewSession,
        setInput: taskInput.setInput,
    })

    const { submissionRevision } = runSubmission

    const primaryAgent = agent.primaryAgent
    const hasLoadedSession = Boolean(agent.session && primaryAgent)
    const mainActiveRunId = primaryAgent?.run.activeRunId
    const mainActive = runSubmission.submitting || Boolean(mainActiveRunId)

    useEffect(() => {
        setFeedback(null)
    }, [projectID, sessionID])

    // 所有页签写操作结果按到达先后覆盖单一 feedback；冷开加载失败 sessionError 在 !hasLoadedSession 时保持独立。
    useIngestFeedback(runSubmission.error?.message ?? '', 'error', setFeedback, runSubmission.clearError)
    useIngestFeedback(runControl.error?.message ?? '', 'error', setFeedback, runControl.clearError)
    useIngestFeedback(commands.error?.message ?? '', 'error', setFeedback, commands.clearError)
    useIngestFeedback(commands.commandNotice, 'notice', setFeedback, commands.clearCommandNotice)
    useIngestFeedback(
        hasLoadedSession ? (sessionData.error?.message ?? '') : '',
        'error',
        setFeedback,
        sessionData.reset,
    )

    const clearFeedback = useCallback(() => setFeedback(null), [])
    const clearNotice = useCallback(() => {
        setFeedback((current) => (current?.kind === 'notice' ? null : current))
    }, [])

    const executeCommand = commands.runCommand
    const commandBusy = commands.busy
    const runCommand = useCallback(async (command: string): Promise<boolean> => {
        if (disabled || commandBusy || !command.trim()) return false
        clearFeedback()
        return executeCommand(command)
    }, [clearFeedback, commandBusy, disabled, executeCommand])

    const submitInput = useCallback(async () => {
        if (disabled) return
        const trimmed = taskInput.input.trim()
        if (!trimmed) return
        if (trimmed.startsWith('/')) {
            await runCommand(trimmed)
            return
        }
        clearFeedback()
        await runSubmission.submit(taskInput.modelChoice)
    }, [clearFeedback, disabled, runCommand, runSubmission, taskInput.input, taskInput.modelChoice])

    const stopMain = useCallback(async () => {
        if (!mainActive) return
        clearFeedback()
        await runSubmission.stopMain()
    }, [clearFeedback, mainActive, runSubmission])

    const stopRunControl = runControl.stop
    const stopSubagent = useCallback(async (agentId: string, runId: string) => {
        if (!agentId || !runId) return
        clearFeedback()
        await stopRunControl(agentId, runId)
    }, [clearFeedback, stopRunControl])

    const releaseSession = sessionData.releaseSession
    const close = useCallback(() => {
        clearFeedback()
        return releaseSession()
    }, [clearFeedback, releaseSession])

    const resetCloseError = sessionData.reset
    const reloadSessionData = sessionData.reload
    const reloadSession = useCallback(() => {
        resetCloseError()
        return reloadSessionData()
    }, [reloadSessionData, resetCloseError])

    const { mutateAsync: changeApprovalMode } = useMutation({
        mutationFn: (mode: ApprovalMode | null) => setSessionApprovalMode(projectID, sessionID, mode),
    })

    const status = agent.pendingApprovals.length > 0
        ? 'waiting'
        : agent.agents.some((item) => Boolean(item.run.activeRunId) || item.run.status === 'executing' || item.run.status === 'waiting')
            ? 'executing'
            : primaryAgent?.run.uncommittedExit || primaryAgent?.run.status === 'failed'
                ? 'failed'
                : primaryAgent?.run.status === 'interrupted'
                    ? 'interrupted'
                    : 'idle'

    const subagentSummary = useMemo<SubagentProgressSummary>(() => {
        let done = 0
        let live = 0
        let failed = 0
        for (const item of agent.subagents) {
            if (item.run.activeRunId || item.run.status === 'executing' || item.run.status === 'waiting') {
                live += 1
            } else if (
                item.run.uncommittedExit
                || item.run.status === 'failed'
                || item.run.status === 'interrupted'
                || item.run.lastOutcome === 'failed'
                || item.run.lastOutcome === 'interrupted'
            ) {
                failed += 1
            } else {
                done += 1
            }
        }
        return { total: agent.subagents.length, done, live, failed }
    }, [agent.subagents])

    return {
        address,
        agent,
        taskInput,
        effectiveProjectID,
        sessionLoading: sessionData.loading,
        sessionError: sessionData.error,
        reloadSession,
        closing: sessionData.closing,
        close,
        mainActive,
        submitting: runSubmission.submitting && !mainActiveRunId,
        mainStopping: runSubmission.stopping || Boolean(primaryAgent && runControl.isStopping(primaryAgent.id)),
        stoppingAgentIds: runControl.stoppingAgentIds,
        busy: commands.busy || sessionData.closing,
        status,
        subagentSummary,
        feedback,
        clearFeedback,
        clearNotice,
        submitInput,
        submissionRevision,
        stopMain,
        stopSubagent,
        changeApprovalMode,
        runCommand,
    }
}
