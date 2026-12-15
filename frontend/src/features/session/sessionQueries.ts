import { queryOptions, skipToken, useQuery, type InfiniteData, type QueryClient } from '@tanstack/react-query'
import type { AgentTotals, CompactionStats, HistoryEntry, HistoryPage, OpenedSession, SessionEvent } from '../../api'
import { markAssistantSaved, type AgentStreamingOutput } from '../run/streaming'
import { applySessionEvent, initialSnapshot, type SessionData } from './applySessionEvent'

export type SessionAddress = Pick<SessionEvent, 'projectId' | 'sessionId'>
const root = ({ projectId, sessionId }: SessionAddress) => ['session', projectId, sessionId] as const
export const sessionKeys = {
    opening: (addr: SessionAddress) => [...root(addr), 'open'] as const,
    snapshot: (addr: SessionAddress) => [...root(addr), 'snapshot'] as const,
    history: (addr: SessionAddress, id: string) => [...root(addr), 'history', id] as const,
    appended: (addr: SessionAddress, id: string) => [...root(addr), 'history', id, 'appended'] as const,
    output: (addr: SessionAddress, id: string) => [...root(addr), 'output', id] as const,
}

export function clearSession(client: QueryClient, projectId: string, sessionId: string) {
    // 移除同时销毁在途查询，不能在取消等待期间误删后续重新打开的页签。
    client.removeQueries({ queryKey: root({ projectId, sessionId }) })
}

export function initializeSession(client: QueryClient, addr: SessionAddress, opened: OpenedSession) {
    seedHistory(client, addr, opened.primaryAgentId, opened.primaryHistory)
    client.setQueryData(sessionKeys.snapshot(addr), initialSnapshot(opened))
}

function seedHistory(client: QueryClient, addr: SessionAddress, id: string, page: HistoryPage) {
    client.setQueryData<InfiniteData<HistoryPage>>(sessionKeys.history(addr, id), {
        pages: [page], pageParams: [null],
    })
}

export function outputOptions(addr: SessionAddress, id: string) {
    return queryOptions<AgentStreamingOutput | null>({
        queryKey: sessionKeys.output(addr, id), queryFn: skipToken,
        initialData: null,
        structuralSharing: false,
    })
}

export function useSnapshot(addr: SessionAddress) {
    return useQuery<SessionData>({ queryKey: sessionKeys.snapshot(addr), queryFn: skipToken }).data
}

/** 已刷盘的增量单独存放，避免正在翻页的旧快照覆盖新消息。展示时按物理偏移合并。 */
export function receiveSessionEvent(client: QueryClient, event: SessionEvent, selectedId: string) {
    const key = sessionKeys.snapshot(event)
    const data = client.getQueryData<SessionData>(key)
    if (!data) return
    const id = 'agentId' in event ? event.agentId : ''
    const history = sessionKeys.history(event, id)
    const outputKey = sessionKeys.output(event, id)
    if (event.kind === 'history_appended') {
        if (client.getQueryState(history)) {
            client.setQueryData<HistoryEntry[]>(sessionKeys.appended(event, id), (previous = []) =>
                previous.concat(event.data.entries))
        }
        const target = data.agentsById[id]
        if (target) {
            let nextBaseTotal = target.stats.baseTotal
            let totalChanged = false
            for (const entry of event.data.entries) {
                if (entry.kind === 'summary' && entry.compaction) {
                    nextBaseTotal = addCompactionStats(nextBaseTotal, entry.compaction)
                    totalChanged = true
                }
            }
            if (totalChanged) {
                client.setQueryData<SessionData>(key, {
                    ...data,
                    agentsById: {
                        ...data.agentsById,
                        [id]: { ...target, stats: { ...target.stats, baseTotal: nextBaseTotal } },
                    },
                })
            }
        }
        if (event.runId && event.data.entries.some((entry) => entry.kind === 'message' && entry.role === 'assistant')) {
            // 同一代理串行执行回合。正文定稿后由历史接管，审批和工具进度仍更新同一张历史卡片。
            client.setQueryData<AgentStreamingOutput | null>(outputKey, (output) => {
                if (!event.runId || output?.runId !== event.runId) return
                return markAssistantSaved(output)
            })
        }
        return
    }
    if (event.kind === 'subagent_started' && !data.endedRuns.has(event.runId) && !data.agentsById[id]) {
        seedHistory(client, event, id, { entries: event.data.initialHistory, hasMore: false })
    }
    if (event.kind === 'subagent_released' && selectedId !== id && !data.agentsById[id]?.run.activeRunId) {
        client.removeQueries({ queryKey: history })
    }
    const output = client.getQueryData<AgentStreamingOutput | null>(outputKey) ?? null
    const next = applySessionEvent(data, output, event)
    if (next.data !== data) client.setQueryData(key, next.data)
    if (next.output !== output) client.setQueryData(outputKey, next.output)
}

function addCompactionStats(base: AgentTotals, compaction: CompactionStats): AgentTotals {
    return {
        ...base,
        modelRequests: base.modelRequests + compaction.modelRequests,
        usage: {
            inputTokens: base.usage.inputTokens + compaction.usage.inputTokens,
            outputTokens: base.usage.outputTokens + compaction.usage.outputTokens,
            cacheReadInputTokens: base.usage.cacheReadInputTokens + compaction.usage.cacheReadInputTokens,
            cacheCreationInputTokens: base.usage.cacheCreationInputTokens + compaction.usage.cacheCreationInputTokens,
            reportedRequests: base.usage.reportedRequests + compaction.usage.reportedRequests,
            inputReports: base.usage.inputReports + compaction.usage.inputReports,
            outputReports: base.usage.outputReports + compaction.usage.outputReports,
            cacheReadReports: base.usage.cacheReadReports + compaction.usage.cacheReadReports,
            cacheCreationReports: base.usage.cacheCreationReports + compaction.usage.cacheCreationReports,
        },
    }
}
