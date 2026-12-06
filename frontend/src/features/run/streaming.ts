import type { Failure, ModelChoice, ModelRequestStage, SessionEvent, Timing, Usage } from '../../api'

export type StreamingTurnEvent = Extract<
    SessionEvent,
    | { kind: 'turn_started' }
    | { kind: 'turn_ended' }
    | { kind: 'model_request_started' }
    | { kind: 'model_request_ended' }
    | { kind: 'text_delta' }
    | { kind: 'thinking_delta' }
    | { kind: 'tool_call' }
    | { kind: 'tool_started' }
    | { kind: 'tool_approval_required' }
    | { kind: 'tool_approval_resolved' }
    | { kind: 'tool_result' }
>

export type StreamingToolSegment = {
    kind: 'tool'
    callId: string
    name: string
    input: string
    startedTiming?: Timing
    awaitingApproval: boolean
    result?: {
        text: string
        error?: Failure
        timing?: Timing
    }
}

export type StreamingSegment =
    | { kind: 'text'; text: string }
    | { kind: 'thinking'; text: string }
    | StreamingToolSegment

export type ActiveModelRequest = {
    requestId: string
    stage: ModelRequestStage
    retryCount: number
    model: ModelChoice
    startedAt: string
    status: 'running' | 'completed' | 'failed' | 'interrupted'
    timing?: Timing
    usage?: Usage
    error?: Failure
}

export type StreamingTurn = {
    turnId: string
    segments: StreamingSegment[]
    currentRequest?: ActiveModelRequest
    lastError?: Failure
}

export type AgentStreamingOutput = {
    runId: string
    turns: StreamingTurn[]
    activeNonTurnRequest?: ActiveModelRequest
}

export type StreamingOutputs = Record<string, AgentStreamingOutput>

function upsertToolSegment(
    segments: StreamingSegment[],
    callId: string,
    updater: (existing: StreamingToolSegment | undefined) => StreamingToolSegment,
): StreamingSegment[] {
    const index = segments.findIndex((seg) => seg.kind === 'tool' && seg.callId === callId)
    if (index < 0) {
        return segments.concat(updater(undefined))
    }
    const next = segments.slice()
    const current = next[index]
    if (current.kind === 'tool') {
        next[index] = updater(current)
    }
    return next
}

function withTurnSegments(turn: StreamingTurn, segments: StreamingSegment[]): StreamingTurn {
    return {
        turnId: turn.turnId,
        segments,
        currentRequest: turn.currentRequest,
        lastError: turn.lastError,
    }
}

/** 纯不可变函数：按 turnId 归并单条实时流式事件，不修改输入对象。 */
export function reduceStreamingTurn(
    current: AgentStreamingOutput | undefined,
    event: StreamingTurnEvent,
): AgentStreamingOutput | undefined {
    const base: AgentStreamingOutput = current?.runId === event.runId
        ? current
        : { runId: event.runId, turns: [], activeNonTurnRequest: undefined }

    // 摘要或风险审核模型请求可能不绑定具体 turnId。
    if ((event.kind === 'model_request_started' || event.kind === 'model_request_ended') && !event.turnId) {
        if (event.kind === 'model_request_started') {
            return {
                runId: base.runId,
                turns: base.turns,
                activeNonTurnRequest: {
                    requestId: event.data.requestId,
                    stage: event.data.stage,
                    retryCount: event.data.retryCount,
                    model: event.data.model,
                    startedAt: event.data.startedAt,
                    status: 'running',
                },
            }
        }
        return {
            runId: base.runId,
            turns: base.turns,
            activeNonTurnRequest: undefined,
        }
    }

    const turnId = event.turnId
    if (!turnId) {
        return current
    }

    if (event.kind === 'turn_ended') {
        const remaining = base.turns.filter((turn) => turn.turnId !== turnId)
        if (remaining.length === 0 && !base.activeNonTurnRequest) {
            return undefined
        }
        return {
            runId: base.runId,
            turns: remaining,
            activeNonTurnRequest: base.activeNonTurnRequest,
        }
    }

    const turns = base.turns.slice()
    const index = turns.findIndex((turn) => turn.turnId === turnId)
    const existing: StreamingTurn = index >= 0 ? turns[index] : { turnId, segments: [] }
    let nextTurn = existing

    switch (event.kind) {
        case 'turn_started':
            if (index >= 0) return current
            nextTurn = { turnId, segments: [] }
            break

        case 'model_request_started': {
            const isRetry = event.data.retryCount > 0 && event.data.stage === 'iteration'
            nextTurn = {
                turnId: existing.turnId,
                // 重试新一轮迭代模型请求时清除前次尝试的临时流文本与临时报错。
                segments: isRetry ? [] : existing.segments,
                lastError: undefined,
                currentRequest: {
                    requestId: event.data.requestId,
                    stage: event.data.stage,
                    retryCount: event.data.retryCount,
                    model: event.data.model,
                    startedAt: event.data.startedAt,
                    status: 'running',
                },
            }
            break
        }

        case 'model_request_ended': {
            const prevReq = existing.currentRequest
            const nextReq: ActiveModelRequest | undefined = prevReq && prevReq.requestId === event.data.requestId
                ? {
                    requestId: prevReq.requestId,
                    stage: prevReq.stage,
                    retryCount: prevReq.retryCount,
                    model: prevReq.model,
                    startedAt: prevReq.startedAt,
                    status: event.data.status,
                    timing: event.data.timing,
                    usage: event.data.usage,
                    error: event.data.error,
                }
                : prevReq
            nextTurn = {
                turnId: existing.turnId,
                segments: existing.segments,
                currentRequest: nextReq,
                lastError: event.data.status !== 'completed' ? event.data.error : undefined,
            }
            break
        }

        case 'text_delta': {
            if (!event.data.text) return current
            const segments = existing.segments.slice()
            const last = segments[segments.length - 1]
            if (last?.kind === 'text') {
                segments[segments.length - 1] = { kind: 'text', text: last.text + event.data.text }
            } else {
                segments.push({ kind: 'text', text: event.data.text })
            }
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'thinking_delta': {
            if (!event.data.text) return current
            const segments = existing.segments.slice()
            const last = segments[segments.length - 1]
            if (last?.kind === 'thinking') {
                segments[segments.length - 1] = { kind: 'thinking', text: last.text + event.data.text }
            } else {
                segments.push({ kind: 'thinking', text: event.data.text })
            }
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'tool_call': {
            const segments = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name,
                input: event.data.input,
                startedTiming: prev?.startedTiming,
                awaitingApproval: prev?.awaitingApproval ?? false,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'tool_started': {
            const segments = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: prev?.name ?? '',
                input: prev?.input ?? '',
                startedTiming: event.data.timing,
                awaitingApproval: false,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'tool_approval_required': {
            const segments = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name || prev?.name || '',
                input: event.data.input || prev?.input || '',
                startedTiming: prev?.startedTiming,
                awaitingApproval: true,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'tool_approval_resolved': {
            const segments = existing.segments.map((seg): StreamingSegment => (
                seg.kind === 'tool' && seg.callId === event.data.callId
                    ? {
                        kind: 'tool',
                        callId: seg.callId,
                        name: seg.name,
                        input: seg.input,
                        startedTiming: seg.startedTiming,
                        awaitingApproval: false,
                        result: seg.result,
                    }
                    : seg
            ))
            nextTurn = withTurnSegments(existing, segments)
            break
        }

        case 'tool_result': {
            const segments = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name || prev?.name || '',
                input: prev?.input ?? '',
                startedTiming: prev?.startedTiming,
                awaitingApproval: false,
                result: {
                    text: event.data.text,
                    error: event.data.error,
                    timing: event.data.timing,
                },
            }))
            nextTurn = withTurnSegments(existing, segments)
            break
        }
    }

    if (index < 0) {
        turns.push(nextTurn)
    } else {
        turns[index] = nextTurn
    }

    return {
        runId: base.runId,
        turns,
        activeNonTurnRequest: base.activeNonTurnRequest,
    }
}

export function mergeStreamingOutputs(
    outputs: StreamingOutputs,
    agentId: string,
    event: StreamingTurnEvent,
): StreamingOutputs {
    const previous = outputs[agentId]
    const next = reduceStreamingTurn(previous, event)
    if (next === previous) return outputs
    const updated: StreamingOutputs = Object.assign({}, outputs)
    if (!next) {
        if (!(agentId in outputs)) return outputs
        delete updated[agentId]
        return updated
    }
    updated[agentId] = next
    return updated
}
