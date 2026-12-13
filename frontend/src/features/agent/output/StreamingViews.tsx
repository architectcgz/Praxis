import { memo, type ReactNode } from 'react'
import { CircleAlert, LoaderCircle } from 'lucide-react'
import { formatRunFailure, type Failure } from '../../../api'
import type { ActiveModelRequest, StreamingSegment, StreamingTurn } from '../../run/streaming'
import { RunDuration } from '../../timing/DurationLabel'
import type { AgentDirectory } from '../types'
import { MessageMarkdown } from './MarkdownViews'
import { MessageTiming } from './MessageTiming'
import { ThinkingDetails } from './ThinkingDetails'
import { ToolPanelGroup, type ToolPanelItem } from './tools'

type StreamingToolSegment = Extract<StreamingSegment, { kind: 'tool' }>

const stageStatusLabels: Record<ActiveModelRequest['stage'], string> = {
    '': '等待模型响应',
    iteration: '等待模型响应',
    summary: '正在自动压缩上下文摘要',
    risk_review: '正在进行自动风险审核',
}

export const StreamingOutputView = memo(function StreamingOutputView({
    content,
    sessionId,
}: {
    content: string
    sessionId?: string
}) {
    return (
        <article className="message message-assistant" aria-live="polite">
            <MessageMarkdown content={content} streaming sessionId={sessionId} />
        </article>
    )
})

export function PendingOutputView({ agentName, runStartedAt }: { agentName: string; runStartedAt?: string }) {
    return (
        <article className="message message-assistant message-pending" role="status">
            <div className="message-meta">
                <strong>{agentName}</strong>
                <RunDuration startedAt={runStartedAt} label="运行中" />
            </div>
            <div className="message-pending-status">
                <LoaderCircle size={16} className="is-spinning" strokeWidth={1.8} aria-hidden="true" />
                <span>准备执行中</span>
            </div>
        </article>
    )
}

export type AgentActivityViewProps =
    | { kind: 'waiting'; label: string }
    | { kind: 'thinking'; content: string; streaming?: boolean }
    | { kind: 'failure'; failure: Failure }

export const AgentActivityView = memo(function AgentActivityView(props: AgentActivityViewProps) {
    return (
        <div className="agent-activity" aria-live="polite">
            {props.kind === 'waiting' && (
                <div className="message-pending-status">
                    <LoaderCircle size={16} className="is-spinning" strokeWidth={1.8} aria-hidden="true" />
                    <span>{props.label}</span>
                </div>
            )}
            {props.kind === 'thinking' && (
                <ThinkingDetails content={props.content} streaming={props.streaming ?? false} />
            )}
            {props.kind === 'failure' && (
                <div className="message-error-box" role="alert">
                    <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                    <span>{formatRunFailure(props.failure)}</span>
                </div>
            )}
        </div>
    )
})

export function StreamingTurnView({
    agentName,
    agentDirectory,
    runId,
    turn,
    runStartedAt,
    active,
    sessionId,
    continuation = false,
    hasContinuation = false,
    onOpenSubagent,
}: {
    agentName: string
    agentDirectory?: AgentDirectory
    runId: string
    turn: StreamingTurn
    runStartedAt?: string
    active: boolean
    sessionId?: string
    continuation?: boolean
    hasContinuation?: boolean
    onOpenSubagent?: (id: string) => void
}) {
    if (turn.assistantSaved) {
        const request = turn.currentRequest
        return request?.stage === 'risk_review' && request.status === 'running'
            ? <AgentActivityView kind="waiting" label={stageStatusLabels.risk_review} />
            : null
    }
    const renderedSegments: ReactNode[] = []
    let pendingTools: StreamingToolSegment[] = []

    const flushTools = (keyIndex: number) => {
        if (pendingTools.length === 0) return
        const items: ToolPanelItem[] = pendingTools.map((item) => ({
            key: item.callId,
            callId: item.callId,
            name: item.name,
            input: item.input,
            resultText: item.result?.text,
            resultError: item.result?.error,
            timing: item.result?.timing ?? item.startedTiming,
            pendingStatus: item.awaitingApproval
                ? 'awaiting_approval'
                : item.startedTiming
                    ? (active ? 'running' : 'unknown')
                    : 'queued',
        }))
        renderedSegments.push(
            <div className="agent-activity output-activity" key={`tools-${keyIndex}`}>
                <ToolPanelGroup
                    items={items}
                    runId={runId}
                    sessionId={sessionId}
                    agentDirectory={agentDirectory}
                    onOpenSubagent={onOpenSubagent}
                />
            </div>,
        )
        pendingTools = []
    }

    turn.segments.forEach((segment, index) => {
        if (segment.kind === 'tool') {
            pendingTools.push(segment)
            return
        }
        flushTools(index)
        if (segment.kind === 'thinking' && segment.text.trim()) {
            renderedSegments.push(
                <AgentActivityView
                    key={`thinking-${index}`}
                    kind="thinking"
                    content={segment.text}
                    streaming={active && index === turn.segments.length - 1}
                />,
            )
            return
        }
        if (segment.kind === 'text' && segment.text.trim()) {
            renderedSegments.push(
                <StreamingOutputView
                    key={`text-${index}`}
                    content={segment.text}
                    sessionId={sessionId}
                />,
            )
        }
    })
    flushTools(turn.segments.length)

    const currentReq = turn.currentRequest
    const waitingLabel = active && currentReq?.status === 'running' && renderedSegments.length === 0
        ? `${stageStatusLabels[currentReq.stage]}${currentReq.retryCount > 0 ? `（第 ${currentReq.retryCount + 1} 次尝试）` : ''}`
        : undefined

    return (
        <div className={`streaming-turn${hasContinuation ? ' streaming-turn-continued' : ''}`}>
            {!continuation && (
                <div className="message message-assistant streaming-turn-header">
                    <div className="message-meta">
                        <strong>{agentName}</strong>
                        <RunDuration startedAt={runStartedAt} label="运行中" />
                    </div>
                </div>
            )}
            {waitingLabel && <AgentActivityView kind="waiting" label={waitingLabel} />}
            {renderedSegments}
            {turn.lastError && <AgentActivityView kind="failure" failure={turn.lastError} />}
            {currentReq && (
                <div className="agent-activity turn-foot">
                    <MessageTiming
                        usage={currentReq.usage}
                        record={currentReq.timing ?? { startedAt: currentReq.startedAt }}
                        running={active && currentReq.status === 'running'}
                        durationOnly
                    />
                </div>
            )}
        </div>
    )
}
