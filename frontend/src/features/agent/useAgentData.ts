import { useCallback, useMemo, useState } from 'react'
import { skipToken, useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { readHistoryPage, withSignal, type HistoryEntry } from '../../api'
import { toAppError } from '../../shared/errors'
import type { AgentHistory, SessionData } from '../session/applySessionEvent'
import { sessionKeys, useSnapshot, type SessionAddress } from '../session/sessionQueries'
import { aggregateSessionTotals, combineAgentTotals } from './modelUsage'

function useHistory(addr: SessionAddress, id: string) {
    const { data, error, isFetchingNextPage, fetchNextPage, refetch } = useInfiniteQuery({
        queryKey: sessionKeys.history(addr, id),
        enabled: Boolean(id),
        initialPageParam: null as number | null,
        queryFn: ({ pageParam, signal }) => withSignal(signal,
            readHistoryPage(addr.projectId, addr.sessionId, id, pageParam)),
        getNextPageParam: (page) => page.hasMore ? page.nextCursor : null,
    })
    const { data: appended } = useQuery<HistoryEntry[]>({
        queryKey: sessionKeys.appended(addr, id), queryFn: skipToken,
    })
    const entries = useMemo(() => {
        const rows = data?.pages.flatMap((page) => page.entries) ?? []
        const unique = new Map(rows.concat(appended ?? []).map((entry) => [entry.offset, entry]))
        return [...unique.values()].sort((a, b) => a.offset - b.offset)
    }, [data, appended])
    const page = data?.pages.at(-1)
    const history = useMemo<AgentHistory | undefined>(() => {
        if (!id) return undefined
        if (!page) return error ? { status: 'error', error: toAppError(error) } : { status: 'loading' }
        return {
            status: 'ready', entries, hasMore: page.hasMore, nextCursor: page.nextCursor ?? null,
            loadingEarlier: isFetchingNextPage, earlierError: error ? toAppError(error) : null,
        }
    }, [id, page, entries, isFetchingNextPage, error])
    const earlier = useCallback(async () => {
        if (page?.hasMore) await fetchNextPage({ cancelRefetch: false })
    }, [fetchNextPage, page])
    const retry = useCallback(async () => {
        if (page) await earlier()
        else await refetch({ cancelRefetch: false })
    }, [page, earlier, refetch])
    return { history, earlier, retry }
}

export function useAgentData(addr: SessionAddress) {
    const client = useQueryClient()
    const data = useSnapshot(addr)
    const [selection, setSelection] = useState('')
    const primaryAgentId = data?.primaryAgentId ?? ''
    const selectedAgentId = selection || primaryAgentId
    const inspectedId = selectedAgentId === primaryAgentId ? '' : selectedAgentId
    const primary = useHistory(addr, primaryAgentId)
    const inspected = useHistory(addr, inspectedId)
    const selectAgent = useCallback((id: string) => {
        const current = client.getQueryData<SessionData>(sessionKeys.snapshot(addr))
        if (!current?.agentsById[id] || id === selectedAgentId) return
        if (inspectedId && !current.agentsById[inspectedId]?.run.activeRunId) {
            client.removeQueries({ queryKey: sessionKeys.history(addr, inspectedId) })
        }
        setSelection(id)
    }, [addr, client, inspectedId, selectedAgentId])

    const agents = useMemo(() => Object.values(data?.agentsById ?? {}), [data?.agentsById])
    const subagents = useMemo(() => agents.filter((agent) => agent.role === 'subagent'), [agents])
    const agentTotalsById = useMemo(() => Object.fromEntries(agents.map(({ id, stats }) => [
        id, combineAgentTotals(stats.baseTotal, stats.activeRunProgress),
    ])), [agents])
    const sessionTotals = useMemo(() => aggregateSessionTotals(Object.values(agentTotalsById)), [agentTotalsById])
    return {
        session: data?.session, primaryAgentId, primaryAgent: data?.agentsById[primaryAgentId],
        primaryHistory: primary.history, selectedAgentId, inspectedSubagent: data?.agentsById[inspectedId] ?? null,
        inspectedHistory: inspected.history, agents, subagents,
        approvalState: data?.approval ?? null, pendingApprovals: data?.pendingApprovals ?? [],
        approvalStates: data?.approvalStates ?? {}, agentTotalsById, sessionTotals, selectAgent,
        loadPrimaryEarlier: primary.earlier, retryPrimaryHistory: primary.retry,
        loadSubagentEarlier: inspected.earlier, retrySubagentHistory: inspected.retry,
    }
}
