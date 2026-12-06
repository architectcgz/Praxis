import {
    EMPTY_AGENT_TOTALS,
    EMPTY_RUN_STATS,
    type AppError,
    type HistoryPage,
    type ModelChoice,
    type OpenedSession,
    type SessionApprovalState,
    type SessionEvent,
} from '../../api'
import {
    applySessionEvent,
    approvalKey,
    evictInactiveSubagentHistory,
    mergeHistoryEntriesByOffset,
    patchAgentRun,
    patchAgentStats,
    patchReadyHistory,
    patchSessionAgent,
    patchSessionData,
    setRecordEntry,
    withSessionApprovalMode,
    withSessionTitle,
    type AgentHistory,
    type ReadyAgentHistory,
    type SessionAgent,
    type SessionData,
    type SessionOutput,
} from './applySessionEvent'

export type {
    AgentHistory,
    AgentRunState,
    AgentStats,
    ApprovalResolutionState,
    ReadyAgentHistory,
    SessionAgent,
    SessionData,
    SessionLoadStatus,
    SessionOutput,
} from './applySessionEvent'
export {
    approvalKey,
    canLoadEarlierHistory,
    mergeHistoryEntriesByOffset,
    needsInitialHistoryLoad,
} from './applySessionEvent'

/**
 * 多会话完全隔离的双通道内存状态仓库：
 * - data 通道承载低频业务快照（元数据、名册与运行态、独立分页历史容器、审批、草稿、模型选择）；
 * - output 通道仅承载高频实时流增量，隔绝外层外壳、侧栏与页签栏重渲染。
 */
export function createSessionStore(sessionId: string) {
    let data: SessionData = {
        sessionId,
        loadStatus: 'idle',
        loadError: null,
        session: null,
        primaryAgentId: '',
        selectedAgentId: '',
        agentIds: [],
        agentsById: {},
        historyByAgentId: {},
        approval: null,
        pendingApprovals: [],
        approvalStates: {},
        draft: '',
        modelSelection: null,
        endedRuns: new Set(),
    }
    let output: SessionOutput = { streamingOutputs: {} }
    let buffered: SessionEvent[] = []
    let initialized = false

    const dataListeners = new Set<() => void>()
    const outputListeners = new Set<() => void>()

    const emitData = () => {
        for (const listener of Array.from(dataListeners)) {
            listener()
        }
    }

    const emitOutput = () => {
        for (const listener of Array.from(outputListeners)) {
            listener()
        }
    }

    const updateHistory = (agentId: string, updater: (current: AgentHistory | undefined) => AgentHistory) => {
        if (!data.agentsById[agentId]) return
        const current = data.historyByAgentId[agentId]
        const next = updater(current)
        if (next === current) return
        data = patchSessionData(data, {
            historyByAgentId: setRecordEntry(data.historyByAgentId, agentId, next),
        })
        emitData()
    }

    const apply = (event: SessionEvent) => {
        const result = applySessionEvent(sessionId, data, output, event)
        data = result.data
        output = result.output
    }

    return {
        sessionId,
        getData(): SessionData {
            return data
        },
        getOutput(): SessionOutput {
            return output
        },
        subscribeData(listener: () => void): () => void {
            dataListeners.add(listener)
            return () => { dataListeners.delete(listener) }
        },
        subscribeOutput(listener: () => void): () => void {
            outputListeners.add(listener)
            return () => { outputListeners.delete(listener) }
        },

        beginLoad(): void {
            initialized = false
            buffered = []
            data = patchSessionData(data, { loadStatus: 'loading', loadError: null })
            emitData()
        },

        initialize(opened: OpenedSession): void {
            const agentsById: Record<string, SessionAgent> = {}
            const agentIds: string[] = []
            for (const snapshot of opened.agents) {
                const isPrimary = snapshot.role === 'primary'
                agentsById[snapshot.id] = {
                    id: snapshot.id,
                    sessionId: snapshot.sessionId,
                    role: snapshot.role,
                    name: snapshot.name || (isPrimary ? 'Main Agent' : '子代理'),
                    definitionId: snapshot.definitionId || (isPrimary ? 'primary' : 'delegate'),
                    parentAgentId: snapshot.parentAgentId,
                    createdAt: snapshot.createdAt,
                    run: {
                        status: snapshot.state,
                        activeRunId: snapshot.activeRunId || undefined,
                        startedAt: snapshot.runStartedAt || undefined,
                        lastOutcome: snapshot.lastOutcome,
                        lastError: snapshot.lastError,
                        uncommittedExit: null,
                    },
                    stats: {
                        baseTotal: snapshot.baseTotal ?? EMPTY_AGENT_TOTALS,
                        activeRunProgress: snapshot.activeRunProgress ?? EMPTY_RUN_STATS,
                    },
                }
                agentIds.push(snapshot.id)
            }
            const primaryAgentId = opened.primaryAgentId
                || agentIds.find((id) => agentsById[id]?.role === 'primary')
                || agentIds[0]
                || ''

            const historyByAgentId: Record<string, AgentHistory> = {}
            if (primaryAgentId) {
                historyByAgentId[primaryAgentId] = {
                    status: 'ready',
                    entries: mergeHistoryEntriesByOffset([], opened.primaryHistory.entries),
                    hasMore: opened.primaryHistory.hasMore,
                    nextCursor: opened.primaryHistory.nextCursor,
                    loadingEarlier: false,
                    earlierError: null,
                }
            }

            // 仅接纳归属主代理的挂起审批。
            const primaryPendingApprovals = (opened.pendingApprovals ?? []).filter(
                (item) => item.agentId === primaryAgentId,
            )

            data = patchSessionData(data, {
                loadStatus: 'ready',
                loadError: null,
                session: opened.session,
                primaryAgentId,
                selectedAgentId: data.selectedAgentId && agentsById[data.selectedAgentId]
                    ? data.selectedAgentId
                    : primaryAgentId,
                agentIds,
                agentsById,
                historyByAgentId,
                approval: opened.approval,
                pendingApprovals: primaryPendingApprovals,
                approvalStates: {},
                endedRuns: new Set(),
            })
            output = { streamingOutputs: {} }
            initialized = true

            const prevOutput = output
            const queued = buffered
            buffered = []
            for (const event of queued) {
                apply(event)
            }
            emitData()
            if (output !== prevOutput) emitOutput()
        },

        failLoad(error: AppError): void {
            initialized = false
            buffered = []
            data = patchSessionData(data, {
                loadStatus: 'error',
                loadError: error,
            })
            emitData()
        },

        receive(event: SessionEvent): void {
            if (!initialized) {
                buffered.push(event)
                return
            }
            const prevData = data
            const prevOutput = output
            apply(event)
            if (data !== prevData) emitData()
            if (output !== prevOutput) emitOutput()
        },

        /** 提交回执返回瞬间即时采纳 runId，消除提交后到 run_started 之间的事件空窗。 */
        acceptRunStart(agentId: string, runId: string, startedAt: string): void {
            if (!agentId || !runId || data.endedRuns.has(runId)) return
            const current = data.agentsById[agentId]
            if (!current || current.run.activeRunId === runId) return
            const nextAgent = patchSessionAgent(current, {
                run: patchAgentRun(current.run, {
                    status: 'executing',
                    activeRunId: runId,
                    startedAt,
                    uncommittedExit: null,
                }),
                stats: patchAgentStats(current.stats, {
                    activeRunProgress: EMPTY_RUN_STATS,
                }),
            })
            data = patchSessionData(data, {
                agentsById: setRecordEntry(data.agentsById, agentId, nextAgent),
            })
            emitData()
        },

        beginHistoryLoad(agentId: string): void {
            updateHistory(agentId, (current) => (
                current?.status === 'ready'
                    ? patchReadyHistory(current, { loadingEarlier: true, earlierError: null })
                    : { status: 'loading' }
            ))
        },

        mergeHistoryPage(agentId: string, page: HistoryPage): void {
            updateHistory(agentId, (current): ReadyAgentHistory => ({
                status: 'ready',
                entries: mergeHistoryEntriesByOffset(
                    current?.status === 'ready' ? current.entries : [],
                    page.entries,
                ),
                hasMore: page.hasMore,
                nextCursor: page.nextCursor,
                loadingEarlier: false,
                earlierError: null,
            }))
        },

        failHistoryLoad(agentId: string, error: AppError): void {
            updateHistory(agentId, (current) => (
                current?.status === 'ready'
                    ? patchReadyHistory(current, { loadingEarlier: false, earlierError: error })
                    : { status: 'error', error }
            ))
        },

        selectAgent(agentId: string): void {
            if (!agentId || agentId === data.selectedAgentId || !data.agentsById[agentId]) return
            const prevId = data.selectedAgentId
            const historyByAgentId = evictInactiveSubagentHistory(data, prevId)
            data = patchSessionData(data, { selectedAgentId: agentId, historyByAgentId })
            emitData()
        },

        setDraft(text: string): void {
            if (text === data.draft) return
            data = patchSessionData(data, { draft: text })
            emitData()
        },

        setModelSelection(choice: ModelChoice | null): void {
            const current = data.modelSelection
            if (
                current?.providerId === choice?.providerId
                && current?.modelId === choice?.modelId
                && (current?.reasoningLevel ?? '') === (choice?.reasoningLevel ?? '')
            ) {
                return
            }
            data = patchSessionData(data, { modelSelection: choice })
            emitData()
        },

        setApprovalResolving(runId: string, callId: string, resolving: boolean, error?: AppError): void {
            const key = approvalKey(runId, callId)
            data = patchSessionData(data, {
                approvalStates: setRecordEntry(data.approvalStates, key, { resolving, error }),
            })
            emitData()
        },

        updateTitle(title: string, updatedAt?: string): void {
            if (!data.session) return
            if (data.session.title === title && (!updatedAt || data.session.updatedAt === updatedAt)) return
            data = patchSessionData(data, {
                session: withSessionTitle(data.session, title, updatedAt),
            })
            emitData()
        },

        updateApprovalState(approval: SessionApprovalState): void {
            data = patchSessionData(data, {
                approval,
                session: data.session
                    ? withSessionApprovalMode(data.session, approval.sessionMode ?? null)
                    : data.session,
            })
            emitData()
        },
    }
}

export type SessionStore = ReturnType<typeof createSessionStore>
export type AgentOutputSource = Pick<SessionStore, 'getOutput' | 'subscribeOutput'>
