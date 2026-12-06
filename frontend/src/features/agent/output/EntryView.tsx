import { memo, type ReactNode } from 'react'
import { Archive, CheckCircle2, ChevronDown, CircleAlert, CornerDownRight, Flag } from 'lucide-react'
import {
    formatRunFailure,
    type ContentBlock,
    type ModelErrorHistoryEntry,
    type RunSummaryHistoryEntry,
    type SummaryHistoryEntry,
    type ToolCallContentBlock,
} from '../../../api'
import type { StreamingSegment } from '../../run/streaming'
import { formatDuration } from '../../timing/timing'
import type { ConversationBlock } from '../history/entries'
import { formatUsageSummary } from '../modelUsage'
import type { AgentDirectory } from '../types'
import { CopyIconButton } from './CopyIconButton'
import { MessageMarkdown } from './MarkdownViews'
import { MessageTiming } from './MessageTiming'
import { OutputStatus } from './OutputStatus'
import { ThinkingDetails } from './ThinkingDetails'
import { ToolPanelGroup, type ToolPanelItem } from './tools'

type StreamingToolSegment = Extract<StreamingSegment, { kind: 'tool' }>

const stageLabels: Record<ModelErrorHistoryEntry['stage'], string> = {
    iteration: '模型迭代',
    summary: '上下文摘要',
    risk_review: '自动风险审核',
}

/** 分派 4 类持久化历史记录（message / summary / error / run_summary），每项绑定 data-entry-offset 供翻页锚点保活。 */
export const EntryView = memo(function EntryView({
    block,
    agentName,
    agentDirectory,
    sessionId,
    activeRunId,
    liveToolsByCallId,
    onOpenSubagent,
}: {
    block: ConversationBlock
    agentName: string
    agentDirectory?: AgentDirectory
    sessionId?: string
    activeRunId?: string
    liveToolsByCallId?: ReadonlyMap<string, StreamingToolSegment>
    onOpenSubagent?: (id: string) => void
}) {
    if (block.kind === 'summary') {
        return <SummaryEntryCard entry={block.entry} sessionId={sessionId} />
    }
    if (block.kind === 'error') {
        return <ModelErrorEntryCard entry={block.entry} sessionId={sessionId} />
    }
    if (block.kind === 'run_summary') {
        return <RunSummaryEntryCard entry={block.entry} />
    }

    const message = block.entry
    const textContent = message.content
        .filter((item) => item.kind === 'text')
        .map((item) => item.text)
        .join('')

    // 子代理初始委派任务指令独立渲染，绝不伪装为人类用户右置气泡。
    if (message.role === 'user' && message.origin === 'directive') {
        return (
            <AgentDirectiveCard
                offset={block.offset}
                content={textContent}
                createdAt={message.at}
                formattedTime={formatMessageTime(message.at)}
                sessionId={sessionId}
            />
        )
    }

    const messageRole = message.role
    const messageClass = messageRole === 'assistant' || messageRole === 'user' ? messageRole : 'unknown'
    const author = messageRole === 'assistant' ? agentName : messageRole === 'user' ? '你' : '未知来源'
    const segments = messageRole === 'assistant' ? groupAssistantBlocks(message.content) : []

    return (
        <article
            className={`message message-${messageClass}${block.hasContinuation ? ' message-continued' : ''}`}
            data-entry-offset={block.offset}
        >
            {!block.continuation && (
                <div className="message-meta">
                    <strong>{author}</strong>
                    <time dateTime={message.at} title={message.at}>{formatMessageTime(message.at)}</time>
                </div>
            )}
            {messageRole === 'assistant' ? (
                <>
                    {segments.length > 0 ? segments.map((segment) => {
                        if (segment.kind === 'thinking') {
                            return <ThinkingDetails content={segment.text} key={segment.key} />
                        }
                        if (segment.kind === 'text') {
                            return <MessageMarkdown content={segment.text} sessionId={sessionId} key={segment.key} />
                        }
                        const toolItems: ToolPanelItem[] = segment.blocks.map((toolBlock, index) => {
                            const pairedResult = block.pairedResults?.[toolBlock.callId]
                            const liveTool = liveToolsByCallId?.get(toolBlock.callId)
                            return {
                                key: `${toolBlock.callId}-${index}`,
                                callId: toolBlock.callId,
                                name: toolBlock.name,
                                input: toolBlock.input,
                                resultText: liveTool?.result ? liveTool.result.text : pairedResult?.text,
                                resultError: liveTool?.result ? liveTool.result.error : pairedResult?.error,
                                timing: liveTool?.result?.timing ?? liveTool?.startedTiming ?? pairedResult?.timing,
                                pendingStatus: liveTool?.awaitingApproval
                                    ? 'awaiting_approval'
                                    : liveTool?.startedTiming
                                        ? 'running'
                                        : activeRunId
                                            ? 'queued'
                                            : 'unknown',
                            }
                        })
                        return (
                            <ToolPanelGroup
                                key={segment.key}
                                items={toolItems}
                                runId={activeRunId}
                                sessionId={sessionId}
                                agentDirectory={agentDirectory}
                                onOpenSubagent={onOpenSubagent}
                            />
                        )
                    }) : textContent && <MessageMarkdown content={textContent} sessionId={sessionId} />}
                </>
            ) : textContent && <p>{textContent}</p>}
            <MessageActions content={block.hasContinuation ? '' : block.copyContent}>
                {messageRole === 'assistant' && <MessageTiming usage={message.usage} record={message.timing} />}
            </MessageActions>
        </article>
    )
})

/** 子代理初始收到的主代理委派任务卡片（origin === "directive"），与人类用户气泡清晰区分。 */
function AgentDirectiveCard({
    offset,
    content,
    createdAt,
    formattedTime,
    sessionId,
}: {
    offset: number
    content: string
    createdAt: string
    formattedTime: string
    sessionId?: string
}) {
    return (
        <article className="message handoff-message" data-entry-offset={offset}>
            <div className="handoff-card is-directive">
                <div className="handoff-head">
                    <div className="handoff-route">
                        <span className="handoff-pill is-accent">
                            <CornerDownRight size={12} strokeWidth={1.9} aria-hidden="true" />
                            <span>来自主代理的委派</span>
                        </span>
                    </div>
                    <div className="handoff-actions">
                        <time className="handoff-time" dateTime={createdAt} title={createdAt}>{formattedTime}</time>
                        {content && (
                            <CopyIconButton
                                className="message-copy-button"
                                copiedLabel="委派内容已复制"
                                label="复制委派内容"
                                getText={() => content}
                            />
                        )}
                    </div>
                </div>
                <div className="handoff-body">
                    {content
                        ? <MessageMarkdown content={content} sessionId={sessionId} />
                        : <p className="output-muted">无委派正文</p>}
                </div>
            </div>
        </article>
    )
}

function SummaryEntryCard({ entry, sessionId }: { entry: SummaryHistoryEntry; sessionId?: string }) {
    return (
        <article className="message entry-system-card entry-summary-card" data-entry-offset={entry.offset}>
            <details className="entry-summary-details">
                <summary className="entry-system-head">
                    <Archive size={14} strokeWidth={1.8} aria-hidden="true" />
                    <strong>上下文摘要</strong>
                    <span className="entry-system-badge">已压缩早期历史</span>
                    <time dateTime={entry.at} title={entry.at}>{formatMessageTime(entry.at)}</time>
                    <MessageTiming record={entry.timing} usage={entry.usage} />
                    <ChevronDown className="entry-summary-chevron" size={14} aria-hidden="true" />
                </summary>
                <div className="entry-summary-body">
                    {entry.text
                        ? <MessageMarkdown content={entry.text} sessionId={sessionId} />
                        : <p className="output-muted">摘要内容为空</p>}
                </div>
            </details>
        </article>
    )
}

function ModelErrorEntryCard({ entry, sessionId }: { entry: ModelErrorHistoryEntry; sessionId?: string }) {
    const statusLabel = entry.status === 'interrupted' ? '已中断' : '失败'
    const partialText = (entry.partial ?? [])
        .filter((block) => block.kind === 'text')
        .map((block) => block.text)
        .join('')
    const partialThinking = (entry.partial ?? [])
        .filter((block) => block.kind === 'thinking')
        .map((block) => block.text)
        .join('')

    return (
        <details className="message entry-model-request" data-entry-offset={entry.offset}>
            <summary className="entry-model-request-summary">
                <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                <span className="entry-model-request-title">
                    {stageLabels[entry.stage]}{statusLabel} · 第 {entry.retryCount + 1} 次尝试
                </span>
                <MessageTiming record={entry.timing} usage={entry.usage} />
                <ChevronDown className="entry-model-request-chevron" size={14} aria-hidden="true" />
            </summary>
            <div className="entry-model-request-body">
                <div className="message-error-box" role="alert">
                    <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                    <span>{formatRunFailure(entry.error)}</span>
                </div>
                {partialThinking && <ThinkingDetails content={partialThinking} />}
                {partialText && (
                    <div className="entry-model-request-partial">
                        <span className="entry-section-kicker">本次请求的部分输出</span>
                        <MessageMarkdown content={partialText} sessionId={sessionId} />
                    </div>
                )}
            </div>
        </details>
    )
}

function RunSummaryEntryCard({ entry }: { entry: RunSummaryHistoryEntry }) {
    const outcomeStatus = entry.outcome === 'completed'
        ? 'completed'
        : entry.outcome === 'interrupted'
            ? 'cancelled'
            : 'failed'
    const outcomeLabel = entry.outcome === 'completed'
        ? '执行完成'
        : entry.outcome === 'interrupted'
            ? '已中止'
            : '执行失败'
    const formattedUsage = formatUsageSummary(entry.run.usage, entry.run.modelRequests, '本次执行累计用量')

    return (
        <article className={`message entry-run-summary is-${entry.outcome}`} data-entry-offset={entry.offset}>
            <div className="entry-run-summary-bar">
                <div className="entry-run-summary-left">
                    {entry.outcome === 'completed'
                        ? <CheckCircle2 size={13} strokeWidth={1.9} aria-hidden="true" />
                        : <Flag size={13} strokeWidth={1.9} aria-hidden="true" />}
                    <OutputStatus status={outcomeStatus} label={outcomeLabel} />
                    <span className="entry-run-summary-metrics">
                        {entry.run.turns} 轮 · {entry.run.modelRequests} 次请求 · {entry.run.toolCalls} 次工具
                    </span>
                </div>
                <div className="entry-run-summary-right">
                    <span className="operation-duration">{formatDuration(entry.durationMs)}</span>
                    {formattedUsage.labels.length > 0 && (
                        <span className="operation-token-usage" title={formattedUsage.details}>
                            {formattedUsage.labels.map((label) => <span key={label}>{label}</span>)}
                        </span>
                    )}
                    <time className="entry-run-summary-time" dateTime={entry.at} title={entry.at}>
                        {formatMessageTime(entry.at)}
                    </time>
                </div>
            </div>
            {entry.error && (
                <div className="message-error-box entry-run-summary-error" role="alert">
                    <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                    <span>{formatRunFailure(entry.error)}</span>
                </div>
            )}
        </article>
    )
}

type AssistantSegment =
    | { key: string; kind: 'thinking'; text: string }
    | { key: string; kind: 'text'; text: string }
    | { key: string; kind: 'tools'; blocks: ToolCallContentBlock[] }

function groupAssistantBlocks(blocks: ContentBlock[]): AssistantSegment[] {
    const segments: AssistantSegment[] = []
    blocks.forEach((block, index) => {
        if (block.kind === 'thinking') {
            if (block.text.trim()) segments.push({ key: `thinking-${index}`, kind: 'thinking', text: block.text })
            return
        }
        if (block.kind === 'text') {
            if (block.text.trim()) segments.push({ key: `text-${index}`, kind: 'text', text: block.text })
            return
        }
        if (block.kind !== 'tool_call') return
        const last = segments[segments.length - 1]
        if (last?.kind === 'tools') {
            segments[segments.length - 1] = { key: last.key, kind: 'tools', blocks: last.blocks.concat(block) }
            return
        }
        segments.push({ key: `tools-${index}`, kind: 'tools', blocks: [block] })
    })
    return segments
}

function MessageActions({ content, children }: { content: string; children?: ReactNode }) {
    return (
        <div className="message-copy-actions">
            {children}
            {content && (
                <CopyIconButton
                    className="message-copy-button"
                    copiedLabel="消息已复制"
                    label="复制消息"
                    getText={() => content}
                />
            )}
        </div>
    )
}

let dateFormatter: Intl.DateTimeFormat | null = null

function formatMessageTime(value: string): string {
    const date = new Date(value)
    if (Number.isNaN(date.getTime())) return '未知时间'
    if (!dateFormatter) {
        dateFormatter = new Intl.DateTimeFormat(undefined, {
            year: 'numeric',
            month: '2-digit',
            day: '2-digit',
            hour: '2-digit',
            minute: '2-digit',
            second: '2-digit',
        })
    }
    return dateFormatter.format(date)
}
