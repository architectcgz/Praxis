import { memo, type ReactNode } from 'react'
import { Archive, ChevronDown, CircleAlert, CircleStop, CornerDownRight } from 'lucide-react'
import { DateTime, formatDateTime } from '../../../components/ui'
import {
    formatRunFailure,
    type ContentBlock,
    type ModelErrorHistoryEntry,
    type RunSummaryHistoryEntry,
    type SummaryHistoryEntry,
} from '../../../api'
import type { StreamingToolSegment } from '../../run/streaming'
import { formatDuration } from '../../timing/timing'
import type { ConversationBlock } from '../history/entries'
import { formatUsageSummary } from '../modelUsage'
import type { AgentDirectory } from '../types'
import { CopyIconButton } from './CopyIconButton'
import { MessageMarkdown } from './MarkdownViews'
import { MessageTiming } from './MessageTiming'
import { ThinkingDetails } from './ThinkingDetails'
import { ToolPanelGroup, type ToolPanelItem } from './tools'

const stageLabels: Record<ModelErrorHistoryEntry['stage'], string> = {
    '': '模型请求',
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
        return <RunSummaryMeta entry={block.entry} standalone />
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
                    <DateTime value={message.at} fallback="未知时间" />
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
                            const liveTool = pairedResult ? undefined : liveToolsByCallId?.get(toolBlock.callId)
                            return {
                                key: `${toolBlock.callId}-${index}`,
                                callId: toolBlock.callId,
                                name: toolBlock.name,
                                input: toolBlock.input,
                                resultText: liveTool?.result ? liveTool.result.text : pairedResult?.text,
                                resultError: liveTool?.result ? liveTool.result.error : pairedResult?.error,
                                timing: liveTool?.result?.timing ?? pairedResult?.timing,
                                startedAt: liveTool?.startedTiming?.startedAt,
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
            {block.runSummary && <RunSummaryMeta entry={block.runSummary} />}
            <MessageActions content={block.hasContinuation ? '' : block.copyContent}>
                {messageRole === 'assistant' && !block.runSummary && (
                    <MessageTiming
                        usage={message.usage}
                        record={message.timing}
                        durationOnly={block.hasContinuation}
                    />
                )}
            </MessageActions>
        </article>
    )
})

/** 子代理初始收到的主代理委派任务卡片（origin === "directive"），与人类用户气泡清晰区分。 */
function AgentDirectiveCard({
    offset,
    content,
    createdAt,
    sessionId,
}: {
    offset: number
    content: string
    createdAt: string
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
                        <DateTime value={createdAt} className="handoff-time" fallback="未知时间" />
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
                    <DateTime value={entry.at} fallback="未知时间" />
                    <MessageTiming record={entry.timing} usage={entry.usage} compaction={entry.compaction} />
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
    const statusLabel = entry.kind === 'interrupted' ? '已中断' : '失败'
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
                    {stageLabels[entry.stage]}{statusLabel}
                </span>
                <MessageTiming record={entry.timing} usage={entry.usage} />
                <ChevronDown className="entry-model-request-chevron" size={14} aria-hidden="true" />
            </summary>
            <div className="entry-model-request-body">
                {entry.kind === 'error' && (
                    <div className="message-error-box" role="alert">
                        <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                        <span>{formatRunFailure(entry.error)}</span>
                    </div>
                )}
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

function RunSummaryMeta({ entry, standalone = false }: { entry: RunSummaryHistoryEntry; standalone?: boolean }) {
    const outcomeLabel = entry.outcome === 'completed'
        ? '执行完成'
        : entry.outcome === 'interrupted'
            ? '已中止'
            : '执行失败'
    const formattedUsage = formatUsageSummary(entry.run.usage, entry.run.modelRequests, '本次执行累计用量')
    const finishedAt = formatDateTime(entry.at)
    const hasTokenSegment = formattedUsage.hasAnyReport || entry.run.modelRequests > 0
    const tooltip = [
        `${outcomeLabel} · ${entry.run.turns} 轮 · ${entry.run.modelRequests} 次请求 · ${entry.run.toolCalls} 次工具`,
        `耗时：${formatDuration(entry.durationMs)}`,
        formattedUsage.details,
        finishedAt.valid ? `结束时间：${finishedAt.formatted}` : '',
    ].filter(Boolean).join('\n')

    const content = (
        <>
            {entry.outcome !== 'completed' && (
                <div className="run-summary-notice" role={entry.outcome === 'failed' ? 'alert' : 'status'}>
                    <strong>
                        {entry.outcome === 'failed'
                            ? <CircleAlert size={13} strokeWidth={1.9} aria-hidden="true" />
                            : <CircleStop size={13} strokeWidth={1.9} aria-hidden="true" />}
                        {outcomeLabel}
                    </strong>
                    {entry.error && <span>{formatRunFailure(entry.error)}</span>}
                </div>
            )}
            <div className="run-summary-line" title={tooltip} aria-label={tooltip}>
                <span className="run-summary-group">
                    <span className="run-summary-val">{formatDuration(entry.durationMs)}</span>
                </span>
                {hasTokenSegment && (
                    <>
                        <span className="run-summary-sep" aria-hidden="true" />
                        <span className="run-summary-group">
                            {formattedUsage.hasAnyReport ? (
                                <>
                                    <span>总计 <span className="run-summary-val">{formattedUsage.totalLabel}</span></span>
                                    <span>输入 <span className="run-summary-val">{formattedUsage.inputLabel}</span></span>
                                    <span>输出 <span className="run-summary-val">{formattedUsage.outputLabel}</span></span>
                                    {formattedUsage.cacheRate !== null && (
                                        <span>
                                            缓存{' '}
                                            <span className={formattedUsage.cacheRate > 0 ? 'run-summary-cache' : 'run-summary-val'}>
                                                {formattedUsage.cacheRate}%
                                            </span>
                                        </span>
                                    )}
                                </>
                            ) : (
                                <span>用量未上报</span>
                            )}
                        </span>
                    </>
                )}
                <span className="run-summary-sep" aria-hidden="true" />
                <span className="run-summary-group">
                    <span><span className="run-summary-val">{entry.run.modelRequests}</span> 次请求</span>
                    {entry.run.toolCalls > 0 && (
                        <span><span className="run-summary-val">{entry.run.toolCalls}</span> 次工具</span>
                    )}
                </span>
            </div>
        </>
    )

    if (standalone) {
        return (
            <article className={`message run-summary-standalone is-${entry.outcome}`} data-entry-offset={entry.offset}>
                {content}
            </article>
        )
    }

    return (
        <div className={`run-summary-slot is-${entry.outcome}`} data-entry-offset={entry.offset}>
            {content}
        </div>
    )
}

type AssistantSegment =
    | { key: string; kind: 'thinking'; text: string }
    | { key: string; kind: 'text'; text: string }
    | { key: string; kind: 'tools'; blocks: Array<{ callId: string; name: string; input: string }> }

function groupAssistantBlocks(blocks: ContentBlock[]): AssistantSegment[] {
    const segments: AssistantSegment[] = []
    blocks.forEach((block, index) => {
        if (block.kind === 'thinking') {
            if (block.text?.trim()) segments.push({ key: `thinking-${index}`, kind: 'thinking', text: block.text })
            return
        }
        if (block.kind === 'text') {
            if (block.text?.trim()) segments.push({ key: `text-${index}`, kind: 'text', text: block.text })
            return
        }
        if (block.kind !== 'tool_call' || !block.callId || !block.name) return
        const call = { callId: block.callId, name: block.name, input: block.input ?? '' }
        const last = segments[segments.length - 1]
        if (last?.kind === 'tools') {
            segments[segments.length - 1] = { key: last.key, kind: 'tools', blocks: last.blocks.concat(call) }
            return
        }
        segments.push({ key: `tools-${index}`, kind: 'tools', blocks: [call] })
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
