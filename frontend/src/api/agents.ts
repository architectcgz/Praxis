import type { CancellablePromise } from '@wailsio/runtime'
import type {
    AgentTotals,
    ContentBlock,
    HistoryEntry,
    RunStats,
    UsageTotals,
} from '../../bindings/praxis/core'
import {
    RunBindings,
    SessionBindings,
    type ApprovalDecision,
    type HistoryPage,
    type StartRunResult,
    type SubmitUserInputRequest,
} from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

export type {
    AgentRole,
    AgentState,
    AgentTotals,
    ContentBlock,
    HistoryEntry,
    ModelChoice,
    RunOutcome,
    RunStats,
    Timing,
    Usage,
    UsageTotals,
} from '../../bindings/praxis/core'

export type {
    AgentSnapshot,
    ApprovalDecision,
    HistoryPage,
    PendingApproval,
    StartRunResult,
    SubmitUserInputRequest,
} from '../../bindings/praxis/wails/bindings'

export type ModelRequestStage = 'iteration' | 'summary' | 'risk_review'

export type TextContentBlock = ContentBlock & { kind: 'text' }
export type ThinkingContentBlock = ContentBlock & { kind: 'thinking' }
export type ToolCallContentBlock = ContentBlock & { kind: 'tool_call' }
export type ToolResultContentBlock = ContentBlock & { kind: 'tool_result' }

export type MessageHistoryEntry = HistoryEntry & { kind: 'message' }
export type SummaryHistoryEntry = HistoryEntry & { kind: 'summary' }
export type ModelErrorHistoryEntry = HistoryEntry & { kind: 'error'; stage: ModelRequestStage }
export type RunSummaryHistoryEntry = HistoryEntry & { kind: 'run_summary' }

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

export const EMPTY_RUN_STATS: RunStats = {
    turns: 0,
    modelRequests: 0,
    toolCalls: 0,
    usage: EMPTY_USAGE_TOTALS,
}

export const EMPTY_AGENT_TOTALS: AgentTotals = {
    runs: 0,
    turns: 0,
    modelRequests: 0,
    toolCalls: 0,
    usage: EMPTY_USAGE_TOTALS,
}

const DEFAULT_HISTORY_LIMIT = 50

export function readHistoryPage(
    sessionId: string,
    agentId: string,
    before?: number | null,
    limit = DEFAULT_HISTORY_LIMIT,
): CancellablePromise<HistoryPage> {
    return callBinding(() => SessionBindings.ReadHistoryPage(sessionId, agentId, before ?? null, limit)).then((page) => ({
        entries: page.entries ?? [],
        hasMore: Boolean(page.hasMore),
        nextCursor: page.nextCursor ?? null,
    }))
}

export function submitUserInput(req: SubmitUserInputRequest): CancellablePromise<StartRunResult> {
    return callBinding(() => RunBindings.SubmitUserInput(req))
}

export function stopRun(sessionId: string, agentId: string, runId: string): CancellablePromise<void> {
    return callBinding(() => RunBindings.StopRun(sessionId, agentId, runId))
}

export function resolveApproval(decision: ApprovalDecision): CancellablePromise<void> {
    return callBinding(() => RunBindings.ResolveApproval(decision))
}
