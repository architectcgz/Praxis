import { useCallback, useEffect, useMemo, useRef, useSyncExternalStore } from 'react'
import { readHistoryPage, type AgentTotals } from '../../api'
import { toAppError } from '../../shared/errors'
import {
    canLoadEarlierHistory,
    needsInitialHistoryLoad,
    type AgentHistory,
    type SessionAgent,
    type SessionStore,
} from '../session/sessionStore'
import { aggregateSessionTotals, combineAgentTotals } from './modelUsage'

const DEFAULT_PAGE_SIZE = 50

/**
 * 专注单 Agent 数据域：
 * 管理按物理 offset 向上翻页、点选历史子代理按需懒加载首屏、局部失败重试、单 Agent 请求代次与全量用量汇总；
 * 不代管输入框草稿或模型选择器状态。
 */
export function useAgentData(store: SessionStore) {
    const requestGenRef = useRef(new Map<string, number>())
    const data = useSyncExternalStore(store.subscribeData, store.getData)

    const primaryAgent: SessionAgent | null = data.primaryAgentId
        ? (data.agentsById[data.primaryAgentId] ?? null)
        : null
    const primaryHistory: AgentHistory | undefined = data.primaryAgentId
        ? data.historyByAgentId[data.primaryAgentId]
        : undefined
    const inspectedSubagent: SessionAgent | null = data.selectedAgentId && data.selectedAgentId !== data.primaryAgentId
        ? (data.agentsById[data.selectedAgentId] ?? null)
        : null
    const inspectedHistory: AgentHistory | undefined = inspectedSubagent
        ? data.historyByAgentId[inspectedSubagent.id]
        : undefined

    const loadAgentPage = useCallback(async (agentId: string, older: boolean) => {
        const snapshot = store.getData()
        if (!snapshot.agentsById[agentId]) return
        const currentHistory = snapshot.historyByAgentId[agentId]
        const isLoading = currentHistory?.status === 'loading'
            || (currentHistory?.status === 'ready' && currentHistory.loadingEarlier)
        if (isLoading) return
        if (older && !canLoadEarlierHistory(currentHistory)) return

        const gen = (requestGenRef.current.get(agentId) ?? 0) + 1
        requestGenRef.current.set(agentId, gen)
        store.beginHistoryLoad(agentId)

        try {
            const cursor = older && currentHistory?.status === 'ready' ? currentHistory.nextCursor : null
            const page = await readHistoryPage(store.sessionId, agentId, cursor, DEFAULT_PAGE_SIZE)
            if (requestGenRef.current.get(agentId) === gen) {
                store.mergeHistoryPage(agentId, page)
            }
        } catch (reason) {
            if (requestGenRef.current.get(agentId) === gen) {
                store.failHistoryLoad(agentId, toAppError(reason))
            }
        }
    }, [store])

    const loadPrimaryEarlier = useCallback(async () => {
        const id = store.getData().primaryAgentId
        if (!id) return
        await loadAgentPage(id, true)
    }, [loadAgentPage, store])

    const retryPrimaryHistory = useCallback(async () => {
        const current = store.getData()
        const id = current.primaryAgentId
        if (!id) return
        await loadAgentPage(id, canLoadEarlierHistory(current.historyByAgentId[id]))
    }, [loadAgentPage, store])

    const loadSubagentEarlier = useCallback(async () => {
        const current = store.getData()
        const id = current.selectedAgentId
        if (!id || id === current.primaryAgentId) return
        await loadAgentPage(id, true)
    }, [loadAgentPage, store])

    const retrySubagentHistory = useCallback(async () => {
        const current = store.getData()
        const id = current.selectedAgentId
        if (!id || id === current.primaryAgentId) return
        await loadAgentPage(id, canLoadEarlierHistory(current.historyByAgentId[id]))
    }, [loadAgentPage, store])

    // 点选尚未加载正文的历史子代理时，触发单次按需懒加载首屏。
    const selectedId = data.selectedAgentId
    const selectedNeedsInitialLoad = Boolean(
        inspectedSubagent && needsInitialHistoryLoad(data.historyByAgentId[inspectedSubagent.id]),
    )

    useEffect(() => {
        if (selectedNeedsInitialLoad && selectedId) {
            void loadAgentPage(selectedId, false)
        }
    }, [loadAgentPage, selectedId, selectedNeedsInitialLoad])

    useEffect(() => {
        const map = requestGenRef.current
        return () => {
            map.clear()
        }
    }, [])

    const agents = useMemo(
        () => data.agentIds.map((id) => data.agentsById[id]).filter((item): item is SessionAgent => Boolean(item)),
        [data.agentIds, data.agentsById],
    )

    const subagents = useMemo(
        () => agents.filter((item) => item.role === 'subagent'),
        [agents],
    )

    const agentTotalsById = useMemo<Record<string, AgentTotals>>(
        () => Object.fromEntries(agents.map((item) => [item.id, combineAgentTotals(item.stats.baseTotal, item.stats.activeRunProgress)])),
        [agents],
    )

    const sessionTotals = useMemo(
        () => aggregateSessionTotals(Object.values(agentTotalsById)),
        [agentTotalsById],
    )

    const outputStore = useMemo(
        () => ({ getOutput: store.getOutput, subscribeOutput: store.subscribeOutput }),
        [store],
    )

    return {
        session: data.session,
        draft: data.draft,
        modelSelection: data.modelSelection,
        loadStatus: data.loadStatus,
        loadError: data.loadError,
        primaryAgentId: data.primaryAgentId,
        primaryAgent,
        primaryHistory,
        selectedAgentId: data.selectedAgentId,
        inspectedSubagent,
        inspectedHistory,
        agents,
        subagents,
        historyByAgentId: data.historyByAgentId,
        approvalState: data.approval,
        pendingApprovals: data.pendingApprovals,
        approvalStates: data.approvalStates,
        agentTotalsById,
        sessionTotals,
        outputStore,
        selectAgent: store.selectAgent,
        updateApprovalState: store.updateApprovalState,
        loadPrimaryEarlier,
        retryPrimaryHistory,
        loadSubagentEarlier,
        retrySubagentHistory,
    }
}
