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
    status: 'running' | Extract<SessionEvent, { kind: 'model_request_ended' }>['data']['status']
    timing?: Timing
    usage?: Usage
    error?: Failure
}

export type StreamingTurn = {
    turnId: string
    assistantSaved?: boolean
    segments: StreamingSegment[]
    currentRequest?: ActiveModelRequest
    lastError?: Failure
}

export type AgentStreamingOutput = {
    runId: string
    turns: StreamingTurn[]
    activeNonTurnRequest?: ActiveModelRequest
    /** 仅随历史卡片需要感知的实时工具状态变更才替换引用；无活跃历史工具时恒为 null。 */
    liveToolsByCallId: ReadonlyMap<string, StreamingToolSegment> | null
}

function isLiveHistoryTool(turn: StreamingTurn, segment: StreamingToolSegment): boolean {
    if (!segment.callId) return false
    return Boolean(
        turn.assistantSaved
        || segment.awaitingApproval
        || segment.startedTiming
        || segment.result,
    )
}

function buildLiveToolsByCallId(
    turns: readonly StreamingTurn[],
): ReadonlyMap<string, StreamingToolSegment> | null {
    let map: Map<string, StreamingToolSegment> | null = null
    for (const turn of turns) {
        for (const segment of turn.segments) {
            if (segment.kind === 'tool' && isLiveHistoryTool(turn, segment)) {
                map ??= new Map()
                map.set(segment.callId, segment)
            }
        }
    }
    return map
}

function upsertToolSegment(
    segments: StreamingSegment[],
    callId: string,
    updater: (existing: StreamingToolSegment | undefined) => StreamingToolSegment,
): { segments: StreamingSegment[]; updated: StreamingToolSegment } {
    const index = segments.findIndex((seg) => seg.kind === 'tool' && seg.callId === callId)
    if (index < 0) {
        const updated = updater(undefined)
        return { segments: segments.concat(updated), updated }
    }
    const next = segments.slice()
    const current = next[index]
    const updated = updater(current.kind === 'tool' ? current : undefined)
    next[index] = updated
    return { segments: next, updated }
}

function withTurnSegments(turn: StreamingTurn, segments: StreamingSegment[]): StreamingTurn {
    return { ...turn, segments }
}

/** 定稿助手消息交由持久化历史列表接管后，仅保留工具段供历史卡片续接审批与执行状态。 */
export function markAssistantSaved(output: AgentStreamingOutput): AgentStreamingOutput {
    let liveToolsChanged = false
    const turns = output.turns.map((turn) => {
        const toolSegments = turn.segments.filter((segment) => segment.kind === 'tool')
        if (!turn.assistantSaved && toolSegments.some((segment) => Boolean(segment.callId))) {
            liveToolsChanged = true
        }
        return {
            ...turn,
            assistantSaved: true,
            segments: toolSegments,
        }
    })
    return {
        ...output,
        turns,
        liveToolsByCallId: liveToolsChanged ? buildLiveToolsByCallId(turns) : output.liveToolsByCallId,
    }
}

/** 纯不可变函数：按 turnId 归并单条实时流式事件，不修改输入对象。 */
export function reduceStreamingTurn(
    current: AgentStreamingOutput | undefined,
    event: StreamingTurnEvent,
): AgentStreamingOutput | undefined {
    const base: AgentStreamingOutput = current?.runId === event.runId
        ? current
        : { runId: event.runId, turns: [], activeNonTurnRequest: undefined, liveToolsByCallId: null }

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
                liveToolsByCallId: base.liveToolsByCallId,
            }
        }
        return {
            runId: base.runId,
            turns: base.turns,
            activeNonTurnRequest: undefined,
            liveToolsByCallId: base.liveToolsByCallId,
        }
    }

    const turnId = event.turnId
    if (!turnId) {
        return current
    }

    if (event.kind === 'turn_ended') {
        const removed = base.turns.find((turn) => turn.turnId === turnId)
        const remaining = removed ? base.turns.filter((turn) => turn.turnId !== turnId) : base.turns
        if (remaining.length === 0 && !base.activeNonTurnRequest) {
            return undefined
        }
        if (!removed) {
            return current
        }
        const removedHadLiveTools = removed.segments.some(
            (segment) => segment.kind === 'tool' && isLiveHistoryTool(removed, segment),
        )
        return {
            runId: base.runId,
            turns: remaining,
            activeNonTurnRequest: base.activeNonTurnRequest,
            liveToolsByCallId: removedHadLiveTools ? buildLiveToolsByCallId(remaining) : base.liveToolsByCallId,
        }
    }

    const turns = base.turns.slice()
    const index = turns.findIndex((turn) => turn.turnId === turnId)
    const existing: StreamingTurn = index >= 0 ? turns[index] : { turnId, segments: [] }
    let nextTurn = existing
    let liveToolsChanged = false

    switch (event.kind) {
        case 'turn_started':
            if (index >= 0) return current
            nextTurn = { turnId, segments: [] }
            break

        case 'model_request_started': {
            const isRetry = event.data.retryCount > 0 && event.data.stage === 'iteration'
            if (isRetry) {
                liveToolsChanged = existing.segments.some(
                    (segment) => segment.kind === 'tool' && isLiveHistoryTool(existing, segment),
                )
            }
            nextTurn = {
                ...existing,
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
                    timing: event.data.timing ?? undefined,
                    usage: event.data.usage ?? undefined,
                    error: event.data.error ?? undefined,
                }
                : prevReq
            nextTurn = {
                ...existing,
                currentRequest: nextReq,
                lastError: event.data.status !== 'completed' ? event.data.error ?? undefined : undefined,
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
            const { segments, updated } = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name,
                input: event.data.input,
                startedTiming: prev?.startedTiming,
                awaitingApproval: prev?.awaitingApproval ?? false,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            liveToolsChanged = isLiveHistoryTool(nextTurn, updated)
            break
        }

        case 'tool_started': {
            const { segments, updated } = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: prev?.name ?? '',
                input: prev?.input ?? '',
                startedTiming: event.data.timing,
                awaitingApproval: false,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            liveToolsChanged = isLiveHistoryTool(nextTurn, updated)
            break
        }

        case 'tool_approval_required': {
            const { segments, updated } = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name || prev?.name || '',
                input: event.data.input || prev?.input || '',
                startedTiming: prev?.startedTiming,
                awaitingApproval: true,
                result: prev?.result,
            }))
            nextTurn = withTurnSegments(existing, segments)
            liveToolsChanged = isLiveHistoryTool(nextTurn, updated)
            break
        }

        case 'tool_approval_resolved': {
            let changed = false
            const segments = existing.segments.map((seg): StreamingSegment => {
                if (seg.kind === 'tool' && seg.callId === event.data.callId && seg.awaitingApproval) {
                    changed = true
                    return {
                        kind: 'tool',
                        callId: seg.callId,
                        name: seg.name,
                        input: seg.input,
                        startedTiming: seg.startedTiming,
                        awaitingApproval: false,
                        result: seg.result,
                    }
                }
                return seg
            })
            if (!changed) return current
            nextTurn = withTurnSegments(existing, segments)
            liveToolsChanged = true
            break
        }

        case 'tool_result': {
            const { segments, updated } = upsertToolSegment(existing.segments, event.data.callId, (prev) => ({
                kind: 'tool',
                callId: event.data.callId,
                name: event.data.name || prev?.name || '',
                input: prev?.input ?? '',
                startedTiming: prev?.startedTiming,
                awaitingApproval: false,
                result: {
                    text: event.data.text,
                    error: event.data.error ?? undefined,
                    timing: event.data.timing ?? undefined,
                },
            }))
            nextTurn = withTurnSegments(existing, segments)
            liveToolsChanged = isLiveHistoryTool(nextTurn, updated)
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
        liveToolsByCallId: liveToolsChanged ? buildLiveToolsByCallId(turns) : base.liveToolsByCallId,
    }
}
