import { memo, useMemo } from 'react'
import { AsyncStateView } from '../../../components/ui'
import type { AppError, HistoryEntry } from '../../../api'
import type { AgentStreamingOutput, StreamingSegment } from '../../run/streaming'
import { buildConversationBlocks } from '../history/entries'
import { EntryView } from './EntryView'
import type { AgentDirectory } from '../types'

type StreamingToolSegment = Extract<StreamingSegment, { kind: 'tool' }>

export type EntryHistoryProps = {
    entries: readonly HistoryEntry[]
    agentName: string
    agentDirectory?: AgentDirectory
    sessionId?: string
    activeRunId?: string
    streamingOutput: AgentStreamingOutput | null
    hasEarlier: boolean
    historyLoading: boolean
    historyError: AppError | null
    onLoadEarlier: () => void
    onRetryHistory: () => void
    onOpenSubagent?: (id: string) => void
}

/** 渲染顶部向上翻页控制、局部失败重试与按 offset 排序分组的全部持久化历史条目。 */
export const EntryHistory = memo(function EntryHistory({
    entries,
    agentName,
    agentDirectory,
    sessionId,
    activeRunId,
    streamingOutput,
    hasEarlier,
    historyLoading,
    historyError,
    onLoadEarlier,
    onRetryHistory,
    onOpenSubagent,
}: EntryHistoryProps) {
    const blocks = useMemo(() => buildConversationBlocks(entries), [entries])

    const liveToolsByCallId = useMemo(() => {
        const map = new Map<string, StreamingToolSegment>()
        if (!streamingOutput) return map
        for (const turn of streamingOutput.turns) {
            for (const segment of turn.segments) {
                if (segment.kind === 'tool' && segment.callId) {
                    map.set(segment.callId, segment)
                }
            }
        }
        return map
    }, [streamingOutput])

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
            {blocks.map((block) => (
                <EntryView
                    key={block.offset}
                    block={block}
                    agentName={agentName}
                    agentDirectory={agentDirectory}
                    sessionId={sessionId}
                    activeRunId={activeRunId}
                    liveToolsByCallId={liveToolsByCallId}
                    onOpenSubagent={onOpenSubagent}
                />
            ))}
        </>
    )
})
