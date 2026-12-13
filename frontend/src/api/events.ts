import { Events } from '@wailsio/runtime'
import '../../bindings/events'
import type { SessionEventEnvelope, SessionEventPayloads } from '../../bindings/praxis/wails/bindings'
import { decodeEntry, type HistoryEntry } from './agents'

export type { SessionEventEnvelope }
export const SESSION_EVENT_NAME = 'praxis:session_event'

type Kind = keyof SessionEventPayloads
type Address = Pick<SessionEventEnvelope, 'projectId' | 'sessionId'>
type AgentAddress = Required<Pick<SessionEventEnvelope, 'agentId'>>
type RunAddress = Required<Pick<SessionEventEnvelope, 'agentId' | 'runId'>>
type TurnAddress = Required<Pick<SessionEventEnvelope, 'turnId'>>
// 四档事件坐标：会话级、Agent 历史级（独立摘要无 runId）、模型请求级（摘要/风控可无 turnId）、Run/Turn 级。
type Scope<K extends Kind> = K extends 'session_title_changed' | 'session_approval_updated' ? Address
    : K extends 'history_appended' ? Address & AgentAddress & Partial<Pick<SessionEventEnvelope, 'runId'>>
    : K extends 'model_request_started' | 'model_request_ended' ? Address & RunAddress & Partial<TurnAddress>
    : K extends `turn_${string}` | `tool_${string}` | 'text_delta' | 'thinking_delta'
        ? Address & RunAddress & TurnAddress : Address & RunAddress

type Payloads = Omit<SessionEventPayloads, 'history_appended' | 'subagent_started'> & {
    history_appended: { entries: HistoryEntry[] }
    subagent_started: Omit<SessionEventPayloads['subagent_started'], 'initialHistory'> & {
        initialHistory: HistoryEntry[]
    }
}

type Routed<T extends Record<Kind, object>> = {
    [K in Kind]: Scope<K> & { kind: K; data: T[K] }
}[Kind]

export type SessionEvent = Routed<Payloads>
export type PendingApproval = RunAddress & TurnAddress & Pick<Address, 'sessionId'>
    & SessionEventPayloads['tool_approval_required']
type TitleEvent = Extract<SessionEvent, { kind: 'session_title_changed' }>
type Listener = (event: SessionEvent) => void

// Wails 对自定义 JSON 载荷的 data 不做分支收窄；仅在这个入口关联生成的载荷表与事件身份。
type Envelope = Omit<SessionEventEnvelope, 'kind'> & { kind: string }

function isRouted(event: Envelope): event is Routed<SessionEventPayloads> {
    if (!event.projectId || !event.sessionId || !event.data || typeof event.data !== 'object') return false
    const body: Record<string, unknown> = event.data
    if (event.kind === 'session_title_changed') {
        return typeof body.title === 'string' && typeof body.updatedAt === 'string'
    }
    if (event.kind === 'session_approval_updated') return typeof body.effectiveMode === 'string'
    if (event.kind === 'history_appended') return Boolean(event.agentId) && Array.isArray(body.entries)
    if (!event.agentId || !event.runId) return false
    switch (event.kind) {
        case 'subagent_started': return Array.isArray(body.initialHistory)
        case 'run_started': return typeof body.startedAt === 'string'
        case 'run_not_started': case 'run_exited_uncommitted': return Boolean(body.error)
        case 'run_ended': return Boolean(body.total && body.run)
        case 'agent_state_changed': return typeof body.state === 'string'
        case 'subagent_released': return true
        case 'model_request_started': case 'model_request_ended': return typeof body.requestId === 'string'
        case 'turn_started': case 'turn_ended': return Boolean(event.turnId)
        case 'text_delta': case 'thinking_delta': return Boolean(event.turnId) && typeof body.text === 'string'
        case 'tool_call': case 'tool_started': case 'tool_result':
        case 'tool_approval_required': case 'tool_approval_resolved':
            return Boolean(event.turnId) && typeof body.callId === 'string'
        default: return false
    }
}

function decodeEvent(value: Envelope): SessionEvent | null {
    if (!isRouted(value)) return null
    switch (value.kind) {
        case 'history_appended':
            return { ...value, data: { entries: (value.data.entries ?? []).map(decodeEntry) } }
        case 'subagent_started': {
            const initialHistory = (value.data.initialHistory ?? []).map(decodeEntry)
            return { ...value, data: { ...value.data, initialHistory } }
        }
        default: return value
    }
}

const tabs = new Map<string, Set<Listener>>()
const directory = new Set<(event: TitleEvent) => void>()
let unsubscribeGlobal: (() => void) | undefined

function connect() {
    unsubscribeGlobal ??= Events.On(SESSION_EVENT_NAME, ({ data }) => {
        const event = decodeEvent(data)
        if (!event) return
        if (event.kind === 'session_title_changed') {
            for (const handler of [...directory]) handler(event)
        }
        const listeners = tabs.get(event.sessionId)
        if (listeners) for (const handler of [...listeners]) handler(event)
    })
}

function disconnectIfUnused() {
    if (tabs.size || directory.size) return
    unsubscribeGlobal?.()
    unsubscribeGlobal = undefined
}

/** 目录独立于页签存活，后台标题即使在关页后也可更新。 */
export function subscribeTitles(listener: (event: TitleEvent) => void) {
    directory.add(listener)
    connect()
    return () => {
        directory.delete(listener)
        disconnectIfUnused()
    }
}

export function subscribeSessionEvents(projectId: string, sessionId: string, listener: Listener) {
    const listeners = tabs.get(sessionId) ?? new Set<Listener>()
    const receive = (event: SessionEvent) => {
        if (projectId === event.projectId) listener(event)
    }
    listeners.add(receive)
    tabs.set(sessionId, listeners)
    connect()
    return () => {
        if (!listeners.delete(receive)) return
        if (!listeners.size) tabs.delete(sessionId)
        disconnectIfUnused()
    }
}
