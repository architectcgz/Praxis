import {
    EMPTY_AGENT_TOTALS, EMPTY_RUN_STATS,
    type AgentSnapshot, type AppError, type Failure, type HistoryEntry, type OpenedSession,
    type PendingApproval, type RunStats, type SessionEvent, type Usage, type UsageTotals,
} from '../../api'
import { reduceStreamingTurn, type AgentStreamingOutput } from '../run/streaming'

export type SessionAgent = Pick<AgentSnapshot, 'id' | 'sessionId' | 'parentAgentId' | 'createdAt'> & {
    name: string
    definitionId: string
    role: `${AgentSnapshot['role']}`
    run: {
        status: `${AgentSnapshot['state']}`
        activeRunId?: string
        startedAt?: string
        lastOutcome?: AgentSnapshot['lastOutcome']
        lastError?: Failure
        uncommittedExit: Failure | null
    }
    stats: { baseTotal: AgentSnapshot['baseTotal']; activeRunProgress: RunStats }
}

export type ReadyAgentHistory = {
    status: 'ready'
    entries: HistoryEntry[]
    hasMore: boolean
    nextCursor: number | null
    loadingEarlier: boolean
    earlierError: AppError | null
}
export type AgentHistory = { status: 'loading' } | { status: 'error'; error: AppError } | ReadyAgentHistory
export type ApprovalResolutionState = { resolving: boolean; error?: AppError }
export type SessionData = Pick<OpenedSession, 'session' | 'primaryAgentId' | 'approval'> & {
    agentsById: Record<string, SessionAgent>
    pendingApprovals: PendingApproval[]
    approvalStates: Record<string, ApprovalResolutionState>
    endedRuns: ReadonlySet<string>
}

export function approvalKey(runId: string, callId: string) {
    return `${runId}:${callId}`
}

export function initialSnapshot(opened: OpenedSession): SessionData {
    const agentsById: Record<string, SessionAgent> = {}
    for (const agent of opened.agents) {
        const primary = agent.role === 'primary'
        agentsById[agent.id] = {
            id: agent.id, sessionId: agent.sessionId, role: agent.role,
            name: agent.name || (primary ? 'Main Agent' : '子代理'),
            definitionId: agent.definitionId || (primary ? 'primary' : 'delegate'),
            parentAgentId: agent.parentAgentId, createdAt: agent.createdAt,
            run: {
                status: agent.state, activeRunId: agent.activeRunId, startedAt: agent.runStartedAt,
                lastOutcome: agent.lastOutcome, uncommittedExit: null,
            },
            stats: { baseTotal: agent.baseTotal, activeRunProgress: agent.activeRunProgress ?? EMPTY_RUN_STATS },
        }
    }
    return {
        session: opened.session, primaryAgentId: opened.primaryAgentId, approval: opened.approval,
        agentsById, pendingApprovals: [], approvalStates: {}, endedRuns: new Set(),
    }
}

/** 只变更受影响的快照与单个代理输出。历史正文独立分页，不随每次增量重建。 */
export function applySessionEvent(
    data: SessionData,
    output: AgentStreamingOutput | null,
    event: Exclude<SessionEvent, { kind: 'history_appended' }>,
) {
    const session = data.session
    if (event.kind === 'session_title_changed') {
        return { data: { ...data, session: { ...session, ...event.data } }, output }
    }
    if (event.kind === 'session_approval_updated') {
        const approval = { sessionId: session.id, ...event.data }
        return { data: { ...data, approval, session: { ...session, approvalMode: approval.sessionMode } }, output }
    }
    const { agentId, runId } = event
    const agent = data.agentsById[agentId]
    if (data.endedRuns.has(runId)) return { data, output }
    const update = (next: SessionAgent) => {
        data = { ...data, agentsById: { ...data.agentsById, [agentId]: next } }
    }
    if (event.kind === 'subagent_started') {
        const { name, definitionId, parentAgentId, createdAt } = event.data
        if (!agent) update({
            id: agentId, sessionId: session.id, role: 'subagent', name, definitionId, parentAgentId, createdAt,
            run: { status: 'executing', activeRunId: runId, startedAt: createdAt, uncommittedExit: null },
            stats: { baseTotal: EMPTY_AGENT_TOTALS, activeRunProgress: EMPTY_RUN_STATS },
        })
        return { data, output }
    }
    if (!agent) return { data, output }
    const { run, stats } = agent
    switch (event.kind) {
        case 'run_not_started':
            return { data: { ...data, endedRuns: new Set(data.endedRuns).add(runId) }, output }
        case 'run_started':
            if (run.activeRunId && run.activeRunId !== runId) return { data, output }
            update({
                ...agent,
                run: {
                    ...run, activeRunId: runId, startedAt: event.data.startedAt, uncommittedExit: null,
                    status: run.status === 'waiting' ? 'waiting' : 'executing',
                },
                stats: run.activeRunId ? stats : { ...stats, activeRunProgress: EMPTY_RUN_STATS },
            })
            return { data, output: output?.runId === runId ? output : null }
        case 'run_ended':
        case 'run_exited_uncommitted': {
            data = removeApprovals({ ...data, endedRuns: new Set(data.endedRuns).add(runId) }, runId)
            if (run.activeRunId && run.activeRunId !== runId) return { data, output }
            const finished = { ...run, activeRunId: undefined, status: event.data.state }
            if (event.kind === 'run_ended') {
                update({
                    ...agent,
                    run: {
                        ...finished, lastOutcome: event.data.outcome,
                        lastError: event.data.error ?? undefined, uncommittedExit: null,
                    },
                    stats: { baseTotal: event.data.total, activeRunProgress: EMPTY_RUN_STATS },
                })
            } else {
                // 未提交结算不能推进持久化累计。
                update({ ...agent, run: { ...finished, uncommittedExit: event.data.error } })
            }
            return { data, output: null }
        }
        case 'subagent_released':
            return { data, output }
    }
    if (run.activeRunId !== runId) return { data, output }
    const progress = stats.activeRunProgress
    const advance = (patch: Partial<RunStats>) => update({
        ...agent, stats: { ...stats, activeRunProgress: { ...progress, ...patch } },
    })
    switch (event.kind) {
        case 'agent_state_changed':
            update({ ...agent, run: { ...run, status: event.data.state } })
            return { data, output }
        case 'turn_ended':
            advance({ turns: progress.turns + 1 })
            break
        case 'model_request_ended':
            advance({ modelRequests: progress.modelRequests + 1, usage: addUsage(progress.usage, event.data.usage) })
            break
        case 'tool_result':
            advance({ toolCalls: progress.toolCalls + 1 })
            break
        case 'tool_approval_required': {
            if (agentId !== data.primaryAgentId) break
            const item = { sessionId: session.id, agentId, runId, turnId: event.turnId, ...event.data }
            const remaining = data.pendingApprovals.filter((p) => p.runId !== runId || p.callId !== item.callId)
            data = { ...data, pendingApprovals: remaining.concat(item) }
            break
        }
        case 'tool_approval_resolved':
            data = removeApprovals(data, runId, event.data.callId)
    }
    return { data, output: reduceStreamingTurn(output ?? undefined, event) ?? null }
}

function removeApprovals(data: SessionData, runId: string, callId?: string): SessionData {
    const approvalStates = { ...data.approvalStates }
    const pendingApprovals = data.pendingApprovals.filter((item) => {
        if (item.runId !== runId || (callId && item.callId !== callId)) return true
        delete approvalStates[approvalKey(runId, item.callId)]
        return false
    })
    return { ...data, approvalStates, pendingApprovals }
}

/** 供应商未报告的字段不计入报告次数；明确报告的零值仍然计数。 */
function addUsage(total: UsageTotals, usage?: Usage | null): UsageTotals {
    if (!usage) return total
    const fields = [
        ['inputTokens', 'inputReports'], ['outputTokens', 'outputReports'],
        ['cacheReadInputTokens', 'cacheReadReports'], ['cacheCreationInputTokens', 'cacheCreationReports'],
    ] as const
    const next = { ...total }
    for (const [tokens, count] of fields) {
        const value = usage[tokens]
        if (value == null) continue
        next[tokens] += value
        next[count]++
    }
    if (fields.some(([tokens]) => usage[tokens] != null)) next.reportedRequests++
    return next
}
