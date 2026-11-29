import { useCallback, useEffect, useMemo, useState } from 'react'
import { activeRunId, type ModelOption, type ModelSelection } from '../../api'
import { readableError } from '../../shared/errors'
import { useAgentData } from '../agent/useAgentData'
import { useRunControl } from '../run/useRunControl'
import { useSessionData } from '../session/useSessionData'
import { createSessionStore } from '../session/sessionStore'
import { useRunSubmission } from '../run/useRunSubmission'
import { useWorkspaceCommands } from './useWorkspaceCommands'

export type SessionPageOptions = {
    sessionID: string
    title?: string
    models: ModelOption[]
    defaultModel: ModelSelection
    createNewSession: (projectID: string) => Promise<boolean>
}

export type SubagentProgressSummary = {
    total: number
    done: number
    live: number
    waiting: number
    failed: number
}

/** 页面只组合身份、动作和操作反馈，不持有其他 Hook 的请求资源。 */
export function useSessionPage({ sessionID, title, models, defaultModel, createNewSession }: SessionPageOptions) {
    const [store] = useState(() => createSessionStore(sessionID))
    const data = useSessionData(store)
    const { session, updateTitle } = data
    const agents = useAgentData({ store, models, defaultModel })
    const mainControl = useRunControl(sessionID, activeRunId(agents.mainAgent))
    const subagentControl = useRunControl(sessionID, activeRunId(agents.subagent))
    const submission = useRunSubmission({
        sessionID,
        input: agents.input,
        modelSelection: agents.modelSelection,
        mainActive: Boolean(activeRunId(agents.mainAgent)),
        setInput: agents.setInput,
    })
    const commands = useWorkspaceCommands({
        projectID: session?.projectId || '',
        createNewSession,
        setInput: agents.setInput,
    })
    const [submissionRevision, setSubmissionRevision] = useState(0)

    useEffect(() => { if (title !== undefined) updateTitle(title) }, [title, updateTitle])

    const submitInput = async () => {
        if (agents.input.trim().startsWith('/')) await commands.runCommand(agents.input.trim())
        else if (await submission.submitRun()) setSubmissionRevision((current) => current + 1)
    }

    const operationError = submission.error || mainControl.error || subagentControl.error || commands.error
    const error = operationError || (data.sessionError ? readableError(data.sessionError) : '')
    const clearSubmissionError = submission.clearError
    const clearMainControlError = mainControl.clearError
    const clearSubagentControlError = subagentControl.clearError
    const clearCommandError = commands.clearError
    const clearError = useCallback(() => {
        clearSubmissionError()
        clearMainControlError()
        clearSubagentControlError()
        clearCommandError()
    }, [clearSubmissionError, clearMainControlError, clearSubagentControlError, clearCommandError])

    const status = agents.agents.some((item) => item.state === 'waiting') ? 'waiting'
        : agents.agents.some((item) => item.state === 'executing') ? 'executing'
        : agents.mainAgent?.state === 'failed' ? 'failed'
        : agents.mainAgent?.state === 'interrupted' ? 'interrupted'
        : 'idle'

    const subagentSummary = useMemo<SubagentProgressSummary>(() => {
        const subagents = agents.agents.filter((item) => item.Kind === 'subagent')
        let done = 0
        let live = 0
        let waiting = 0
        let failed = 0
        for (const item of subagents) {
            if (item.state === 'waiting') waiting += 1
            else if (item.state === 'executing') live += 1
            else if (item.state === 'failed' || item.state === 'interrupted') failed += 1
            else done += 1
        }
        return { total: subagents.length, done, live, waiting, failed }
    }, [agents.agents])

    return {
        ...agents,
        session,
        sessionLoading: data.sessionLoading,
        busy: submission.busy || mainControl.busy || subagentControl.busy || commands.busy || data.closing,
        refreshing: data.sessionLoading,
        status,
        subagentSummary,
        error,
        errorCode: submission.error ? submission.errorCode : undefined,
        clearError,
        submitInput,
        submissionRevision,
        stopMain: mainControl.stop,
        stopSubagent: subagentControl.stop,
        runCommand: commands.runCommand,
        commandNotice: commands.commandNotice,
        clearCommandNotice: commands.clearCommandNotice,
        close: data.releaseSession,
    }
}
