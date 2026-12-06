import { useCallback, useEffect, useMemo, useState } from 'react'
import { updateSession, type ApprovalMode, type ModelCatalog } from '../../api'
import { useAgentData } from '../agent/useAgentData'
import { useAgentTaskInput } from '../agent/useAgentTaskInput'
import { useRunControl } from '../run/useRunControl'
import { useRunSubmission } from '../run/useRunSubmission'
import { createSessionStore } from '../session/sessionStore'
import { useSessionData } from '../session/useSessionData'
import { useWorkspaceCommands } from './useWorkspaceCommands'

export type SessionPageOptions = {
    sessionID: string
    projectID?: string
    title?: string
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

/** 显式组合单会话页签的 SessionStore、Agent 数据、输入选择器、提交/停止控制与工作区命令，不做隐式对象解包。 */
export function useSessionPage({
    sessionID,
    projectID = '',
    title,
    catalog,
    disabled,
    createNewSession,
}: SessionPageOptions) {
    const [store] = useState(() => createSessionStore(sessionID))
    const sessionData = useSessionData(store)
    const agent = useAgentData(store)
    const taskInput = useAgentTaskInput(
        catalog,
        agent.draft,
        agent.modelSelection,
        store.setDraft,
        store.setModelSelection,
    )
    const runSubmission = useRunSubmission(store, { disabled })
    const runControl = useRunControl(sessionID)

    const effectiveProjectID = agent.session?.projectId || projectID
    const commands = useWorkspaceCommands({
        projectID: effectiveProjectID,
        createNewSession,
        setInput: taskInput.setInput,
    })

    const [submissionRevision, setSubmissionRevision] = useState(0)

    useEffect(() => {
        if (title !== undefined) {
            store.updateTitle(title)
        }
    }, [store, title])

    const primaryAgent = agent.primaryAgent
    const mainActiveRunId = primaryAgent?.run.activeRunId
    const mainActive = Boolean(mainActiveRunId)

    const submitInput = useCallback(async () => {
        if (disabled) return
        const trimmed = taskInput.input.trim()
        if (!trimmed) return
        if (trimmed.startsWith('/')) {
            await commands.runCommand(trimmed)
            return
        }
        const ok = await runSubmission.submit(taskInput.modelChoice)
        if (ok) {
            setSubmissionRevision((current) => current + 1)
        }
    }, [commands, disabled, runSubmission, taskInput.input, taskInput.modelChoice])

    const stopMain = useCallback(async () => {
        if (!primaryAgent || !mainActiveRunId) return
        await runControl.stop(primaryAgent.id, mainActiveRunId)
    }, [mainActiveRunId, primaryAgent, runControl])

    const stopSubagent = useCallback(async (agentId: string, runId: string) => {
        await runControl.stop(agentId, runId)
    }, [runControl])

    const changeApprovalMode = useCallback(async (mode: ApprovalMode | null) => {
        if (!effectiveProjectID) return
        await updateSession(effectiveProjectID, sessionID, {
            setApprovalMode: true,
            approvalMode: mode,
        })
        const current = store.getData().approval
        if (current) {
            store.updateApprovalState({
                globalMode: current.globalMode,
                sessionMode: mode,
                effectiveMode: mode ?? current.globalMode,
            })
        }
    }, [effectiveProjectID, sessionID, store])

    const clearSubmissionError = runSubmission.clearError
    const clearRunControlError = runControl.clearError
    const clearCommandError = commands.clearError
    const clearError = useCallback(() => {
        clearSubmissionError()
        clearRunControlError()
        clearCommandError()
    }, [clearCommandError, clearRunControlError, clearSubmissionError])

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
        store,
        agent,
        taskInput,
        effectiveProjectID,
        sessionLoading: sessionData.loading,
        sessionError: sessionData.error,
        reloadSession: sessionData.reload,
        closing: sessionData.closing,
        close: sessionData.releaseSession,
        mainActive,
        mainStopping: primaryAgent ? runControl.isStopping(primaryAgent.id) : false,
        stoppingAgentIds: runControl.stoppingAgentIds,
        busy: runSubmission.submitting || commands.busy || sessionData.closing,
        status,
        subagentSummary,
        bannerError,
        clearError,
        submitInput,
        submissionRevision,
        stopMain,
        stopSubagent,
        changeApprovalMode,
        runCommand: commands.runCommand,
        commandNotice: commands.commandNotice,
        clearCommandNotice: commands.clearCommandNotice,
    }
}
