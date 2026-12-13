import { memo, useMemo } from 'react'
import { AsyncStateView, ErrorBoundary, RenderFallback } from '../../../components/ui'
import type { AppError, HistoryEntry } from '../../../api'
import type { StreamingToolSegment } from '../../run/streaming'
import { buildConversationBlocks, type ConversationBlock } from '../history/entries'
import { EntryView } from './EntryView'
import type { AgentDirectory } from '../types'

export type EntryHistoryProps = {
    entries: readonly HistoryEntry[]
    agentName: string
    agentDirectory?: AgentDirectory
    sessionId?: string
    activeRunId?: string
    liveToolsByCallId: ReadonlyMap<string, StreamingToolSegment> | null
    hasEarlier: boolean
    historyLoading: boolean
    historyError: AppError | null
    onLoadEarlier: () => void
    onRetryHistory: () => void
    onOpenSubagent?: (id: string) => void
}

function inspectBlockLiveTools(
    block: ConversationBlock,
    liveToolsByCallId: ReadonlyMap<string, StreamingToolSegment> | null,
): { hasUnpairedTools: boolean; matchedLiveTools: ReadonlyMap<string, StreamingToolSegment> | undefined } {
    if (block.kind !== 'message' || block.entry.role !== 'assistant') {
        return { hasUnpairedTools: false, matchedLiveTools: undefined }
    }
    let hasUnpairedTools = false
    let hasMatchedLive = false
    for (const item of block.entry.content) {
        if (item.kind !== 'tool_call' || !item.callId || block.pairedResults?.[item.callId]) continue
        hasUnpairedTools = true
        if (liveToolsByCallId?.has(item.callId)) {
            hasMatchedLive = true
            break
        }
    }
    return {
        hasUnpairedTools,
        matchedLiveTools: hasMatchedLive ? (liveToolsByCallId ?? undefined) : undefined,
    }
}

/** 渲染顶部向上翻页控制、局部失败重试与按 offset 排序分组的全部持久化历史条目。 */
export const EntryHistory = memo(function EntryHistory({
    entries,
    agentName,
    agentDirectory,
    sessionId,
    activeRunId,
    liveToolsByCallId,
    hasEarlier,
    historyLoading,
    historyError,
    onLoadEarlier,
    onRetryHistory,
    onOpenSubagent,
}: EntryHistoryProps) {
    const blocks = useMemo(() => buildConversationBlocks(entries), [entries])

    return (
        <>
            {hasEarlier && (
                <div className="thread-top-slot">
                    <button
                        className="quiet-button"
                        type="button"
                        disabled={historyLoading}
                        onClick={onLoadEarlier}
                        aria-busy={historyLoading}
                    >
                        {historyLoading ? '正在加载更早历史…' : '加载更早历史'}
                    </button>
                </div>
            )}
            {historyError && (
                <div className="thread-top-slot">
                    <AsyncStateView
                        compact
                        state={{
                            status: 'error',
                            title: '加载历史失败',
                            error: historyError,
                            onRetry: onRetryHistory,
                            retryLabel: '重试加载',
                        }}
                    />
                </div>
            )}
            {blocks.map((block) => {
                const { hasUnpairedTools, matchedLiveTools } = inspectBlockLiveTools(block, liveToolsByCallId)
                return (
                    <ErrorBoundary
                        key={block.offset}
                        resetKeys={[sessionId, block.offset]}
                        onError={(error, info) => {
                            console.error('历史记录条目渲染失败。', { sessionId, offset: block.offset }, error, info)
                        }}
                        fallback={({ reset }) => (
                            <article className="message" data-entry-offset={block.offset}>
                                <RenderFallback
                                    compact
                                    title="该条内容显示异常"
                                    description="这条对话记录发生意外的界面渲染异常，其余内容不受影响。"
                                    onRetry={reset}
                                />
                            </article>
                        )}
                    >
                        <EntryView
                            block={block}
                            agentName={agentName}
                            agentDirectory={agentDirectory}
                            sessionId={sessionId}
                            activeRunId={hasUnpairedTools ? activeRunId : undefined}
                            liveToolsByCallId={matchedLiveTools}
                            onOpenSubagent={onOpenSubagent}
                        />
                    </ErrorBoundary>
                )
            })}
        </>
    )
})
