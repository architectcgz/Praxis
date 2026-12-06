import { Events } from '@wailsio/runtime'
import '../../bindings/events'
import type { SessionEventEnvelope } from '../../bindings/praxis/wails/bindings'
import type {
    AgentState,
    AgentTotals,
    ApprovalMode,
    Failure,
    HistoryEntry,
    ModelChoice,
    RunOutcome,
    RunStats,
    Timing,
    Usage,
} from '../../bindings/praxis/core'
import type { ModelRequestStage } from './agents'

export type { SessionEventEnvelope } from '../../bindings/praxis/wails/bindings'

export const SESSION_EVENT_NAME = 'praxis:session_event'

/**
 * 后端经单一静态事件通道 praxis:session_event 推送的全部 20 种业务事件，
 * 严格对齐 contract-events 线缆 JSON 契约。
 */
export type SessionEvent =
    // 分组 A：会话元数据事件（2 种）
    | {
        kind: 'session_title_changed'
        data: { title: string; updatedAt: string }
    }
    | {
        kind: 'session_approval_updated'
        data: { globalMode: ApprovalMode; sessionMode?: ApprovalMode | null; effectiveMode: ApprovalMode }
    }
    // 分组 B：已持久化历史交付事件（1 种）
    | {
        kind: 'history_appended'
        agentId: string
        runId?: string
        data: { entries: HistoryEntry[] }
    }
    // 分组 C：Run 生命周期与 Agent 状态事件（4 种）
    | {
        kind: 'run_started'
        agentId: string
        runId: string
        data: { startedAt: string }
    }
    | {
        kind: 'run_ended'
        agentId: string
        runId: string
        data: {
            startedAt: string
            endedAt: string
            durationMs: number
            state: AgentState
            outcome: RunOutcome
            error?: Failure
            run: RunStats
            total: AgentTotals
        }
    }
    | {
        kind: 'run_exited_uncommitted'
        agentId: string
        runId: string
        data: {
            state: AgentState
            error: Failure
        }
    }
    | {
        kind: 'agent_state_changed'
        agentId: string
        runId: string
        data: { state: AgentState }
    }
    // 分组 D：子代理协作事件（2 种）
    | {
        kind: 'subagent_started'
        agentId: string
        runId: string
        data: {
            name: string
            definitionId: string
            createdAt: string
            parentAgentId: string
            parentRunId: string
            callId: string
            initialHistory: HistoryEntry[]
        }
    }
    | {
        kind: 'subagent_released'
        agentId: string
        runId: string
        data: Record<string, never>
    }
    // 分组 E：运行期流式活动与主代理审批事件（11 种）
    | {
        kind: 'turn_started'
        agentId: string
        runId: string
        turnId: string
        data: Record<string, never>
    }
    | {
        kind: 'turn_ended'
        agentId: string
        runId: string
        turnId: string
        data: { status: 'completed' | 'failed' | 'interrupted' }
    }
    | {
        kind: 'model_request_started'
        agentId: string
        runId: string
        turnId?: string
        data: {
            requestId: string
            stage: ModelRequestStage
            retryCount: number
            model: ModelChoice
            startedAt: string
        }
    }
    | {
        kind: 'model_request_ended'
        agentId: string
        runId: string
        turnId?: string
        data: {
            requestId: string
            stage: ModelRequestStage
            status: 'completed' | 'failed' | 'interrupted'
            retryCount: number
            timing?: Timing
            usage?: Usage
            error?: Failure
        }
    }
    | {
        kind: 'text_delta'
        agentId: string
        runId: string
        turnId: string
        data: { text: string }
    }
    | {
        kind: 'thinking_delta'
        agentId: string
        runId: string
        turnId: string
        data: { text: string }
    }
    | {
        kind: 'tool_call'
        agentId: string
        runId: string
        turnId: string
        data: { callId: string; name: string; input: string }
    }
    | {
        kind: 'tool_started'
        agentId: string
        runId: string
        turnId: string
        data: { callId: string; timing: Timing }
    }
    | {
        kind: 'tool_approval_required'
        agentId: string
        runId: string
        turnId: string
        data: {
            callId: string
            name: string
            input: string
            action: ApprovalMode
            riskVerdict?: string
            aiRiskReason?: string
        }
    }
    | {
        kind: 'tool_approval_resolved'
        agentId: string
        runId: string
        turnId: string
        data: { callId: string }
    }
    | {
        kind: 'tool_result'
        agentId: string
        runId: string
        turnId: string
        data: {
            callId: string
            name: string
            text: string
            error?: Failure
            timing?: Timing
        }
    }

export type SessionEventListener = (event: SessionEvent) => void

const listenersBySession = new Map<string, Set<SessionEventListener>>()
let unsubscribeGlobal: (() => void) | null = null

function dispatchSessionEnvelope(envelope: SessionEventEnvelope | undefined): void {
    if (
        !envelope
        || typeof envelope !== 'object'
        || typeof envelope.sessionId !== 'string'
        || !envelope.sessionId
        || typeof envelope.kind !== 'string'
    ) {
        return
    }
    const listeners = listenersBySession.get(envelope.sessionId)
    if (!listeners || listeners.size === 0) {
        return
    }
    const event = envelope as unknown as SessionEvent
    for (const subscriber of Array.from(listeners)) {
        try {
            subscriber(event)
        } catch (err) {
            console.error('会话事件订阅回调异常。', err)
        }
    }
}

function ensureGlobalSubscription(): void {
    if (unsubscribeGlobal) {
        return
    }
    unsubscribeGlobal = Events.On(SESSION_EVENT_NAME, (notification) => {
        dispatchSessionEnvelope(notification?.data as SessionEventEnvelope | undefined)
    })
}

/**
 * 单点监听静态强类型事件 praxis:session_event 并按 sessionId 维护引用计数路由：
 * 首位订阅建立全局监听，末位退订幂等注销全局监听，兼容 React 19 Strict Mode 双次挂载/卸载。
 */
export function subscribeSessionEvents(sessionId: string, listener: SessionEventListener): () => void {
    if (!sessionId) {
        return () => {}
    }

    let listeners = listenersBySession.get(sessionId)
    if (!listeners) {
        listeners = new Set<SessionEventListener>()
        listenersBySession.set(sessionId, listeners)
    }
    listeners.add(listener)
    ensureGlobalSubscription()

    let active = true
    return () => {
        if (!active) return
        active = false
        const current = listenersBySession.get(sessionId)
        if (!current) return
        current.delete(listener)
        if (current.size === 0) {
            listenersBySession.delete(sessionId)
        }
        if (listenersBySession.size === 0 && unsubscribeGlobal) {
            const unsub = unsubscribeGlobal
            unsubscribeGlobal = null
            unsub()
        }
    }
}
