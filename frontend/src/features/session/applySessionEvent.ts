import {
    EMPTY_AGENT_TOTALS,
    EMPTY_RUN_STATS,
    type AgentRole,
    type AgentState,
    type AgentTotals,
    type AppError,
    type ApprovalMode,
    type Failure,
    type HistoryEntry,
    type ModelChoice,
    type PendingApproval,
    type RunOutcome,
    type RunStats,
    type Session,
    type SessionApprovalState,
    type SessionEvent,
    type Usage,
    type UsageTotals,
} from '../../api'
import { mergeStreamingOutputs, type StreamingOutputs } from '../run/streaming'

export type AgentRunState = {
    status: AgentState
    activeRunId?: string
    startedAt?: string
    lastOutcome?: RunOutcome
    lastError?: Failure
    uncommittedExit: Failure | null
}

export type AgentStats = {
    baseTotal: AgentTotals
    activeRunProgress: RunStats
}

export type SessionAgent = {
    id: string
    sessionId: string
    role: AgentRole
    name: string
    definitionId: string
    parentAgentId?: string
    createdAt: string
    run: AgentRunState
    stats: AgentStats
}

export type ReadyAgentHistory = {
    status: 'ready'
    entries: HistoryEntry[]
    hasMore: boolean
    nextCursor: number | null
    loadingEarlier: boolean
    earlierError: AppError | null
}

/** 单 Agent 历史分页状态机：未加载时在 historyByAgentId 中缺省（undefined），就绪后才承载条目与向上翻页状态。 */
export type AgentHistory =
    | { status: 'loading' }
    | { status: 'error'; error: AppError }
    | ReadyAgentHistory

export function needsInitialHistoryLoad(history: AgentHistory | undefined): boolean {
    return history === undefined
}

export function canLoadEarlierHistory(history: AgentHistory | undefined): boolean {
    return Boolean(history?.status === 'ready' && history.hasMore && history.nextCursor !== null && !history.loadingEarlier)
}

export type ApprovalResolutionState = {
    resolving: boolean
    error?: AppError
}

export type SessionLoadStatus = 'idle' | 'loading' | 'ready' | 'error'

export type SessionData = {
    sessionId: string
    loadStatus: SessionLoadStatus
    loadError: AppError | null
    session: Session | null
    primaryAgentId: string
    selectedAgentId: string
    agentIds: string[]
    agentsById: Record<string, SessionAgent>
    historyByAgentId: Record<string, AgentHistory>
    approval: SessionApprovalState | null
    pendingApprovals: PendingApproval[]
    approvalStates: Record<string, ApprovalResolutionState>
    draft: string
    modelSelection: ModelChoice | null
    endedRuns: ReadonlySet<string>
}

export type SessionOutput = {
    streamingOutputs: StreamingOutputs
}

export type SessionReduceResult = {
    data: SessionData
    output: SessionOutput
}

export function approvalKey(runId: string, callId: string): string {
    return `${runId}:${callId}`
}

/** 唯一同类型 SessionData 局部不可变更新原语。 */
export function patchSessionData(data: SessionData, patch: Partial<SessionData>): SessionData {
    return Object.assign({}, data, patch)
}

/** 唯一同类型 SessionAgent 局部不可变更新原语。 */
export function patchSessionAgent(agent: SessionAgent, patch: Partial<SessionAgent>): SessionAgent {
    return Object.assign({}, agent, patch)
}

/** 唯一同类型 AgentRunState 局部不可变更新原语。 */
export function patchAgentRun(run: AgentRunState, patch: Partial<AgentRunState>): AgentRunState {
    return Object.assign({}, run, patch)
}

/** 唯一同类型 AgentStats 局部不可变更新原语。 */
export function patchAgentStats(stats: AgentStats, patch: Partial<AgentStats>): AgentStats {
    return Object.assign({}, stats, patch)
}

/** 唯一同类型 ReadyAgentHistory 局部不可变更新原语。 */
export function patchReadyHistory(history: ReadyAgentHistory, patch: Partial<ReadyAgentHistory>): ReadyAgentHistory {
    return Object.assign({}, history, patch)
}

export function setRecordEntry<T>(record: Record<string, T>, key: string, value: T): Record<string, T> {
    const next: Record<string, T> = Object.assign({}, record)
    next[key] = value
    return next
}

export function deleteRecordEntry<T>(record: Record<string, T>, key: string): Record<string, T> {
    if (!(key in record)) return record
    const next: Record<string, T> = Object.assign({}, record)
    delete next[key]
    return next
}

export function withSessionTitle(session: Session, title: string, updatedAt?: string): Session {
    return {
        id: session.id,
        projectId: session.projectId,
        title,
        state: session.state,
        approvalMode: session.approvalMode,
        createdAt: session.createdAt,
        updatedAt: updatedAt ?? session.updatedAt,
    }
}

export function withSessionApprovalMode(session: Session, approvalMode: ApprovalMode | null): Session {
    return {
        id: session.id,
        projectId: session.projectId,
        title: session.title,
        state: session.state,
        approvalMode,
        createdAt: session.createdAt,
        updatedAt: session.updatedAt,
    }
}

/** 按物理字节偏移 offset 去重并严格升序排序，消除跨源重复与时间戳并列乱序。 */
export function mergeHistoryEntriesByOffset(
    existing: readonly HistoryEntry[],
    incoming: readonly HistoryEntry[],
): HistoryEntry[] {
    if (incoming.length === 0) return existing as HistoryEntry[]
    if (existing.length === 0) {
        const dedup = new Map<number, HistoryEntry>()
        for (const item of incoming) dedup.set(item.offset, item)
        return Array.from(dedup.values()).sort((a, b) => a.offset - b.offset)
    }
    const byOffset = new Map<number, HistoryEntry>()
    for (const item of existing) byOffset.set(item.offset, item)
    for (const item of incoming) byOffset.set(item.offset, item)
    return Array.from(byOffset.values()).sort((a, b) => a.offset - b.offset)
}

/** 严格按 contract-history-jsonl 语义累加单次请求用量，保留未知与零值的区别。 */
export function addUsageToTotals(totals: UsageTotals, usage?: Usage | null): UsageTotals {
    if (!usage) return totals
    const hasInput = usage.inputTokens !== undefined && usage.inputTokens !== null
    const hasOutput = usage.outputTokens !== undefined && usage.outputTokens !== null
    const hasCacheRead = usage.cacheReadInputTokens !== undefined && usage.cacheReadInputTokens !== null
    const hasCacheCreation = usage.cacheCreationInputTokens !== undefined && usage.cacheCreationInputTokens !== null
    if (!hasInput && !hasOutput && !hasCacheRead && !hasCacheCreation) {
        return totals
    }
    return {
        inputTokens: totals.inputTokens + (hasInput ? usage.inputTokens! : 0),
        outputTokens: totals.outputTokens + (hasOutput ? usage.outputTokens! : 0),
        cacheReadInputTokens: totals.cacheReadInputTokens + (hasCacheRead ? usage.cacheReadInputTokens! : 0),
        cacheCreationInputTokens: totals.cacheCreationInputTokens + (hasCacheCreation ? usage.cacheCreationInputTokens! : 0),
        reportedRequests: totals.reportedRequests + 1,
        inputReports: totals.inputReports + (hasInput ? 1 : 0),
        outputReports: totals.outputReports + (hasOutput ? 1 : 0),
        cacheReadReports: totals.cacheReadReports + (hasCacheRead ? 1 : 0),
        cacheCreationReports: totals.cacheCreationReports + (hasCacheCreation ? 1 : 0),
    }
}

export function evictInactiveSubagentHistory(
    data: SessionData,
    agentId: string,
): Record<string, AgentHistory> {
    const agent = data.agentsById[agentId]
    if (!agent || agent.role !== 'subagent' || agent.run.activeRunId) {
        return data.historyByAgentId
    }
    return deleteRecordEntry(data.historyByAgentId, agentId)
}

function dropStreamingOutput(output: SessionOutput, agentId: string, runId?: string): SessionOutput {
    const existing = output.streamingOutputs[agentId]
    if (!existing) return output
    if (runId && existing.runId !== runId) return output
    const nextOutputs: StreamingOutputs = Object.assign({}, output.streamingOutputs)
    delete nextOutputs[agentId]
    return { streamingOutputs: nextOutputs }
}

function dropPendingApprovalsForRun(data: SessionData, runId: string): SessionData {
    const remaining = data.pendingApprovals.filter((item) => item.runId !== runId)
    if (remaining.length === data.pendingApprovals.length) return data
    const nextStates: Record<string, ApprovalResolutionState> = Object.assign({}, data.approvalStates)
    for (const removed of data.pendingApprovals) {
        if (removed.runId === runId) {
            delete nextStates[approvalKey(removed.runId, removed.callId)]
        }
    }
    return patchSessionData(data, { pendingApprovals: remaining, approvalStates: nextStates })
}

/** 无副作用纯归约器：完整覆盖 contract-events 全部 20 种业务事件。 */
export function applySessionEvent(
    sessionId: string,
    data: SessionData,
    output: SessionOutput,
    event: SessionEvent,
): SessionReduceResult {
    const updateAgent = (id: string, transform: (agent: SessionAgent) => SessionAgent) => {
        const existing = data.agentsById[id]
        if (!existing) return
        const next = transform(existing)
        if (next === existing) return
        data = patchSessionData(data, { agentsById: setRecordEntry(data.agentsById, id, next) })
    }

    switch (event.kind) {
        // 分组 A：会话元数据事件（2 种，无 runId 过滤）
        case 'session_title_changed': {
            if (!data.session) return { data, output }
            return {
                data: patchSessionData(data, {
                    session: withSessionTitle(data.session, event.data.title, event.data.updatedAt || data.session.updatedAt),
                }),
                output,
            }
        }

        case 'session_approval_updated': {
            const nextApproval: SessionApprovalState = {
                globalMode: event.data.globalMode,
                sessionMode: event.data.sessionMode ?? null,
                effectiveMode: event.data.effectiveMode,
            }
            return {
                data: patchSessionData(data, {
                    approval: nextApproval,
                    session: data.session
                        ? withSessionApprovalMode(data.session, event.data.sessionMode ?? null)
                        : data.session,
                }),
                output,
            }
        }

        // 分组 D：子代理协作事件（2 种）
        case 'subagent_started': {
            const { agentId, runId } = event
            if (data.endedRuns.has(runId)) return { data, output }
            const existing = data.agentsById[agentId]
            const existingHistory = data.historyByAgentId[agentId]
            const existingReady = existingHistory?.status === 'ready' ? existingHistory : undefined
            const sortedInitial = mergeHistoryEntriesByOffset(existingReady?.entries ?? [], event.data.initialHistory ?? [])
            const nextAgent: SessionAgent = existing
                ? patchSessionAgent(existing, {
                    name: event.data.name || existing.name,
                    definitionId: event.data.definitionId || existing.definitionId,
                    parentAgentId: event.data.parentAgentId || existing.parentAgentId,
                    run: patchAgentRun(existing.run, {
                        status: 'executing',
                        activeRunId: runId,
                        startedAt: event.data.createdAt || existing.run.startedAt,
                        uncommittedExit: null,
                    }),
                    stats: patchAgentStats(existing.stats, {
                        activeRunProgress: EMPTY_RUN_STATS,
                    }),
                })
                : {
                    id: agentId,
                    sessionId,
                    role: 'subagent',
                    name: event.data.name || '子代理',
                    definitionId: event.data.definitionId || 'delegate',
                    parentAgentId: event.data.parentAgentId,
                    createdAt: event.data.createdAt,
                    run: {
                        status: 'executing',
                        activeRunId: runId,
                        startedAt: event.data.createdAt,
                        uncommittedExit: null,
                    },
                    stats: {
                        baseTotal: EMPTY_AGENT_TOTALS,
                        activeRunProgress: EMPTY_RUN_STATS,
                    },
                }
            const nextHistory: ReadyAgentHistory = {
                status: 'ready',
                entries: sortedInitial,
                hasMore: existingReady?.hasMore ?? false,
                nextCursor: existingReady?.nextCursor ?? null,
                loadingEarlier: existingReady?.loadingEarlier ?? false,
                earlierError: existingReady?.earlierError ?? null,
            }
            const agentIds = data.agentIds.includes(agentId) ? data.agentIds : data.agentIds.concat(agentId)
            return {
                data: patchSessionData(data, {
                    agentIds,
                    agentsById: setRecordEntry(data.agentsById, agentId, nextAgent),
                    historyByAgentId: setRecordEntry(data.historyByAgentId, agentId, nextHistory),
                }),
                output,
            }
        }

        case 'subagent_released': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing) return { data, output }
            let nextOutput = output
            if (data.selectedAgentId !== agentId) {
                nextOutput = dropStreamingOutput(output, agentId, runId)
                const nextHistoryByAgentId = evictInactiveSubagentHistory(data, agentId)
                if (nextHistoryByAgentId !== data.historyByAgentId) {
                    data = patchSessionData(data, { historyByAgentId: nextHistoryByAgentId })
                }
            }
            return { data, output: nextOutput }
        }

        // 分组 B：已持久化历史交付事件（1 种）
        case 'history_appended': {
            const { agentId, data: payload } = event
            const existing = data.agentsById[agentId]
            if (!existing || !payload.entries?.length) return { data, output }

            const currentHistory = data.historyByAgentId[agentId]

            let latestSummary: Extract<HistoryEntry, { kind: 'run_summary' }> | null = null
            for (const entry of payload.entries) {
                if (entry.kind === 'run_summary') {
                    latestSummary = entry
                }
            }

            if (currentHistory?.status === 'ready') {
                const nextHistory = patchReadyHistory(currentHistory, {
                    entries: mergeHistoryEntriesByOffset(currentHistory.entries, payload.entries),
                })
                data = patchSessionData(data, {
                    historyByAgentId: setRecordEntry(data.historyByAgentId, agentId, nextHistory),
                })
            }

            if (latestSummary) {
                updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                    run: patchAgentRun(agent.run, {
                        lastOutcome: latestSummary.outcome,
                        lastError: latestSummary.error,
                    }),
                    stats: patchAgentStats(agent.stats, {
                        baseTotal: latestSummary.total,
                    }),
                }))
            }
            return { data, output }
        }

        // 分组 C：Run 生命周期与 Agent 状态事件（4 种）
        case 'run_started': {
            const { agentId, runId } = event
            if (data.endedRuns.has(runId)) return { data, output }
            const existing = data.agentsById[agentId]
            if (!existing) return { data, output }

            // 与 acceptRunStart 登记的同 runId 幂等：保留已有流式增量与进度。
            const sameRun = existing.run.activeRunId === runId
            updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                run: patchAgentRun(agent.run, {
                    status: sameRun && agent.run.status === 'waiting' ? 'waiting' : 'executing',
                    activeRunId: runId,
                    startedAt: event.data.startedAt || agent.run.startedAt,
                    uncommittedExit: null,
                }),
                stats: sameRun
                    ? agent.stats
                    : patchAgentStats(agent.stats, { activeRunProgress: EMPTY_RUN_STATS }),
            }))
            const nextOutput = sameRun ? output : dropStreamingOutput(output, agentId)
            return { data, output: nextOutput }
        }

        case 'run_ended': {
            const { agentId, runId } = event
            const nextEnded = new Set(data.endedRuns)
            nextEnded.add(runId)
            data = dropPendingApprovalsForRun(patchSessionData(data, { endedRuns: nextEnded }), runId)
            const nextOutput = dropStreamingOutput(output, agentId, runId)

            const existing = data.agentsById[agentId]
            if (existing && (!existing.run.activeRunId || existing.run.activeRunId === runId)) {
                updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                    run: patchAgentRun(agent.run, {
                        activeRunId: undefined,
                        status: event.data.state,
                        lastOutcome: event.data.outcome,
                        lastError: event.data.error,
                        uncommittedExit: null,
                    }),
                    stats: {
                        baseTotal: event.data.total ?? agent.stats.baseTotal,
                        activeRunProgress: EMPTY_RUN_STATS,
                    },
                }))
            }
            return { data, output: nextOutput }
        }

        case 'run_exited_uncommitted': {
            const { agentId, runId } = event
            const nextEnded = new Set(data.endedRuns)
            nextEnded.add(runId)
            data = dropPendingApprovalsForRun(patchSessionData(data, { endedRuns: nextEnded }), runId)
            const nextOutput = dropStreamingOutput(output, agentId, runId)

            const existing = data.agentsById[agentId]
            if (existing && (!existing.run.activeRunId || existing.run.activeRunId === runId)) {
                // 严禁伪造 run_ended 或覆盖 baseTotal：仅释放运行态并醒目标注未确认落盘风险。
                updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                    run: patchAgentRun(agent.run, {
                        activeRunId: undefined,
                        status: event.data.state,
                        uncommittedExit: event.data.error,
                    }),
                }))
            }
            return { data, output: nextOutput }
        }

        case 'agent_state_changed': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                run: patchAgentRun(agent.run, { status: event.data.state }),
            }))
            return { data, output }
        }

        // 分组 E：运行期流式活动与主代理审批事件（11 种，全部强制 activeRunId === runId && !endedRuns.has(runId)）
        case 'turn_started':
        case 'text_delta':
        case 'thinking_delta':
        case 'model_request_started':
        case 'tool_call':
        case 'tool_started': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            if (nextStreaming === output.streamingOutputs) return { data, output }
            return { data, output: { streamingOutputs: nextStreaming } }
        }

        case 'turn_ended': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                stats: patchAgentStats(agent.stats, {
                    activeRunProgress: {
                        turns: agent.stats.activeRunProgress.turns + 1,
                        modelRequests: agent.stats.activeRunProgress.modelRequests,
                        toolCalls: agent.stats.activeRunProgress.toolCalls,
                        usage: agent.stats.activeRunProgress.usage,
                    },
                }),
            }))
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            const nextOutput = nextStreaming === output.streamingOutputs ? output : { streamingOutputs: nextStreaming }
            return { data, output: nextOutput }
        }

        case 'model_request_ended': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                stats: patchAgentStats(agent.stats, {
                    activeRunProgress: {
                        turns: agent.stats.activeRunProgress.turns,
                        modelRequests: agent.stats.activeRunProgress.modelRequests + 1,
                        toolCalls: agent.stats.activeRunProgress.toolCalls,
                        usage: addUsageToTotals(agent.stats.activeRunProgress.usage, event.data.usage),
                    },
                }),
            }))
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            const nextOutput = nextStreaming === output.streamingOutputs ? output : { streamingOutputs: nextStreaming }
            return { data, output: nextOutput }
        }

        case 'tool_result': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            updateAgent(agentId, (agent) => patchSessionAgent(agent, {
                stats: patchAgentStats(agent.stats, {
                    activeRunProgress: {
                        turns: agent.stats.activeRunProgress.turns,
                        modelRequests: agent.stats.activeRunProgress.modelRequests,
                        toolCalls: agent.stats.activeRunProgress.toolCalls + 1,
                        usage: agent.stats.activeRunProgress.usage,
                    },
                }),
            }))
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            const nextOutput = nextStreaming === output.streamingOutputs ? output : { streamingOutputs: nextStreaming }
            return { data, output: nextOutput }
        }

        case 'tool_approval_required': {
            const { agentId, runId, turnId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            // 仅主代理接纳待审批单，子代理严禁进入审批流程。
            if (agentId === data.primaryAgentId) {
                const nextApproval: PendingApproval = {
                    sessionId,
                    agentId,
                    runId,
                    turnId,
                    callId: event.data.callId,
                    name: event.data.name,
                    input: event.data.input,
                    action: event.data.action,
                    riskVerdict: event.data.riskVerdict,
                    aiRiskReason: event.data.aiRiskReason,
                }
                const filtered = data.pendingApprovals.filter(
                    (item) => !(item.runId === runId && item.callId === nextApproval.callId),
                )
                data = patchSessionData(data, { pendingApprovals: filtered.concat(nextApproval) })
            }
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            const nextOutput = nextStreaming === output.streamingOutputs ? output : { streamingOutputs: nextStreaming }
            return { data, output: nextOutput }
        }

        case 'tool_approval_resolved': {
            const { agentId, runId } = event
            const existing = data.agentsById[agentId]
            if (!existing || existing.run.activeRunId !== runId || data.endedRuns.has(runId)) {
                return { data, output }
            }
            const filtered = data.pendingApprovals.filter(
                (item) => !(item.runId === runId && item.callId === event.data.callId),
            )
            if (filtered.length !== data.pendingApprovals.length) {
                const nextStates: Record<string, ApprovalResolutionState> = Object.assign({}, data.approvalStates)
                delete nextStates[approvalKey(runId, event.data.callId)]
                data = patchSessionData(data, { pendingApprovals: filtered, approvalStates: nextStates })
            }
            const nextStreaming = mergeStreamingOutputs(output.streamingOutputs, agentId, event)
            const nextOutput = nextStreaming === output.streamingOutputs ? output : { streamingOutputs: nextStreaming }
            return { data, output: nextOutput }
        }
    }
}
