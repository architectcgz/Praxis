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
        sessionID,
        modelChoice: taskInput.modelChoice,
        createNewSession,
        setInput: taskInput.setInput,
    })

    const { submissionRevision } = runSubmission

    const primaryAgent = agent.primaryAgent
    const mainActiveRunId = primaryAgent?.run.activeRunId
    const mainActive = runSubmission.submitting || Boolean(mainActiveRunId)

    const clearSubmissionError = runSubmission.clearError
    const clearRunControlError = runControl.clearError
    const clearCommandError = commands.clearError
    const clearCommandNotice = commands.clearCommandNotice
    const clearCloseError = sessionData.reset
    const clearError = useCallback(() => {
        clearCloseError()
        clearSubmissionError()
        clearRunControlError()
        clearCommandError()
    }, [clearCloseError, clearCommandError, clearRunControlError, clearSubmissionError])

    // 发起新页签操作前统一清理各路陈旧错误与命令提示，避免旧错遮蔽新失败或吞掉成功 Toast。
    const clearOperationFeedback = useCallback(() => {
        clearError()
        clearCommandNotice()
    }, [clearCommandNotice, clearError])

    const executeCommand = commands.runCommand
    const runCommand = useCallback(async (command: string): Promise<boolean> => {
        if (disabled || !command.trim()) return false
        clearOperationFeedback()
        return executeCommand(command)
    }, [clearOperationFeedback, disabled, executeCommand])

    const submitInput = useCallback(async () => {
        if (disabled) return
        const trimmed = taskInput.input.trim()
        if (!trimmed) return
        if (trimmed.startsWith('/')) {
            await runCommand(trimmed)
            return
        }
        clearOperationFeedback()
        await runSubmission.submit(taskInput.modelChoice)
    }, [clearOperationFeedback, disabled, runCommand, runSubmission, taskInput.input, taskInput.modelChoice])

    const stopMain = useCallback(async () => {
        if (!mainActive) return
        clearOperationFeedback()
        await runSubmission.stopMain()
    }, [clearOperationFeedback, mainActive, runSubmission])

    const stopRunControl = runControl.stop
    const stopSubagent = useCallback(async (agentId: string, runId: string) => {
        if (!agentId || !runId) return
        clearOperationFeedback()
        await stopRunControl(agentId, runId)
    }, [clearOperationFeedback, stopRunControl])

    const releaseSession = sessionData.releaseSession
    const close = useCallback(() => {
        clearOperationFeedback()
        return releaseSession()
    }, [clearOperationFeedback, releaseSession])

    const { mutateAsync: changeApprovalMode } = useMutation({
        mutationFn: (mode: ApprovalMode | null) => setSessionApprovalMode(projectID, sessionID, mode),
    })

    const operationError = runSubmission.error?.message
        || runControl.error?.message
        || commands.error?.message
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
        close,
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
        stopMain,
        stopSubagent,
        changeApprovalMode,
        runCommand,
        commandNotice: commands.commandNotice,
        clearCommandNotice,
    }
}
