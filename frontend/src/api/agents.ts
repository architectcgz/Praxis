import type { AgentTotals, CompactionStats, RunStats, UsageTotals } from '../../bindings/praxis/core'
import type { ApprovalDecision, CompactSessionRequest, SubmitUserInputRequest } from '../../bindings/praxis/sdk'
import { RunBindings, SessionBindings } from '../../bindings/praxis/wails/bindings'
import type { HistoryEntry as WireEntry } from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'
import { AppError } from './errors'

export type {
    AgentRole,
    AgentState,
    AgentTotals,
    CompactionStats,
    ModelChoice,
    ModelRequestStage,
    RunOutcome,
    RunStats,
    Timing,
    Usage,
    UsageTotals,
} from '../../bindings/praxis/core'
export type { AgentSnapshot, ContentBlock } from '../../bindings/praxis/wails/bindings'
export type {
    ApprovalDecision,
    CompactResult,
    CompactSessionRequest,
    SubmitResult,
    SubmitUserInputRequest,
} from '../../bindings/praxis/sdk'

// 同一扁平历史结构按 kind 收窄；字段值与可空性均来源于生成绑定。
type Entry<K extends string, Fields extends keyof WireEntry> = Omit<WireEntry, 'kind' | Fields> & {
    kind: K
} & { [P in Fields]-?: NonNullable<WireEntry[P]> }

export type MessageHistoryEntry = Entry<'message', 'role' | 'content'>
export type SummaryHistoryEntry = Omit<Entry<'summary', 'text'>, 'compaction'> & { compaction?: CompactionStats }
export type ModelErrorHistoryEntry = Entry<'error', 'stage' | 'error'> | Entry<'interrupted', 'stage'>
export type RunSummaryHistoryEntry = Entry<'run_summary', 'outcome' | 'run' | 'durationMs'>
export type HistoryEntry = MessageHistoryEntry | SummaryHistoryEntry | ModelErrorHistoryEntry
    | RunSummaryHistoryEntry

export function decodeEntry(entry: WireEntry): HistoryEntry {
    switch (entry?.kind) {
        case 'message':
            if (entry.role) return { ...entry, kind: entry.kind, role: entry.role, content: entry.content ?? [] }
            break
        case 'summary':
            return { ...entry, kind: entry.kind, text: entry.text ?? '', compaction: entry.compaction ?? undefined }
        case 'error':
            if (entry.stage && entry.error) {
                return { ...entry, kind: entry.kind, stage: entry.stage, error: entry.error }
            }
            break
        case 'interrupted':
            if (entry.stage) return { ...entry, kind: entry.kind, stage: entry.stage }
            break
        case 'run_summary':
            if (entry.outcome && entry.run && entry.durationMs != null) {
                return { ...entry, kind: entry.kind, outcome: entry.outcome, run: entry.run,
                    durationMs: entry.durationMs }
            }
    }
    throw new AppError('execution_contract_error')
}

export const EMPTY_USAGE_TOTALS: UsageTotals = {
    inputTokens: 0,
    outputTokens: 0,
    cacheReadInputTokens: 0,
    cacheCreationInputTokens: 0,
    reportedRequests: 0,
    inputReports: 0,
    outputReports: 0,
    cacheReadReports: 0,
    cacheCreationReports: 0,
}

export const EMPTY_RUN_STATS: RunStats = { turns: 0, modelRequests: 0, toolCalls: 0, usage: EMPTY_USAGE_TOTALS }
export const EMPTY_AGENT_TOTALS: AgentTotals = { ...EMPTY_RUN_STATS, runs: 0 }

export function readHistoryPage(
    projectId: string, sessionId: string, agentId: string, before?: number | null, limit = 50,
) {
    return callBinding(
        () => SessionBindings.ReadHistoryPage(projectId, sessionId, agentId, before ?? null, limit),
        (page) => ({ ...page, entries: (page.entries ?? []).map(decodeEntry) }),
    )
}

export type HistoryPage = Awaited<ReturnType<typeof readHistoryPage>>

export function submitUserInput(req: SubmitUserInputRequest) {
    return callBinding(() => RunBindings.SubmitUserInput(req))
}

export function compactSession(req: CompactSessionRequest) {
    return callBinding(() => RunBindings.CompactSession(req))
}

export function stopRun(projectId: string, sessionId: string, agentId: string, runId: string) {
    return callBinding(() => RunBindings.StopRun(projectId, sessionId, agentId, runId))
}

export function resolveApproval(decision: ApprovalDecision) {
    return callBinding(() => RunBindings.ResolveApproval(decision))
}
