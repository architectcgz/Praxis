import { useCallback, useMemo, useState } from 'react'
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

/** 每个页签独立持有草稿和模型选择，服务端数据只从双坐标缓存读取。 */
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
    const taskInput = useAgentTaskInput(catalog, runSubmission.draft, model, runSubmission.setDraft, setModel)

    const effectiveProjectID = agent.session?.projectId || projectID
    const commands = useWorkspaceCommands({
        projectID: effectiveProjectID,
        createNewSession,
        setInput: taskInput.setInput,
    })

    const { submissionRevision } = runSubmission

    const primaryAgent = agent.primaryAgent
    const mainActiveRunId = primaryAgent?.run.activeRunId
    const mainActive = runSubmission.submitting || Boolean(mainActiveRunId)

    const submitInput = useCallback(async () => {
        if (disabled) return
        const trimmed = taskInput.input.trim()
        if (!trimmed) return
        if (trimmed.startsWith('/')) {
            await commands.runCommand(trimmed)
            return
        }
        await runSubmission.submit(taskInput.modelChoice)
    }, [commands, disabled, runSubmission, taskInput.input, taskInput.modelChoice])

    const stopSubagent = useCallback(async (agentId: string, runId: string) => {
        await runControl.stop(agentId, runId)
    }, [runControl])

    const { mutateAsync: changeApprovalMode } = useMutation({
        mutationFn: (mode: ApprovalMode | null) => setSessionApprovalMode(projectID, sessionID, mode),
    })

    const clearSubmissionError = runSubmission.clearError
    const clearRunControlError = runControl.clearError
    const clearCommandError = commands.clearError
    const clearCloseError = sessionData.reset
    const clearError = useCallback(() => {
        clearCloseError()
        clearSubmissionError()
        clearRunControlError()
        clearCommandError()
    }, [clearCloseError, clearCommandError, clearRunControlError, clearSubmissionError])

    const operationError = runSubmission.error?.message
        || runControl.error?.message
        || commands.error
        || ''
    const bannerError = operationError
        || (agent.session && sessionData.error ? sessionData.error.message : '')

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
        reloadSession: sessionData.reload,
        closing: sessionData.closing,
        close: sessionData.releaseSession,
        mainActive,
        submitting: runSubmission.submitting && !mainActiveRunId,
        mainStopping: runSubmission.stopping || Boolean(primaryAgent && runControl.isStopping(primaryAgent.id)),
        stoppingAgentIds: runControl.stoppingAgentIds,
        busy: commands.busy || sessionData.closing,
        status,
        subagentSummary,
        bannerError,
        clearError,
        submitInput,
        submissionRevision,
        stopMain: runSubmission.stopMain,
        stopSubagent,
        changeApprovalMode,
        runCommand: commands.runCommand,
        commandNotice: commands.commandNotice,
        clearCommandNotice: commands.clearCommandNotice,
    }
}
