import { useCallback, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { ArrowDown, Bot, MessageSquare } from 'lucide-react'
import { ErrorBoundary, RenderFallback } from '../../components/ui'
import type { AgentStreamingOutput } from '../run/streaming'
import type { ReadyAgentHistory, SessionAgent } from '../session/applySessionEvent'
import { ApprovalGate } from './ToolApprovals'
import { EntryHistory } from './output/EntryHistory'
import type { AgentDirectory } from './types'
import { UncommittedExitBanner } from './output/OutputStatus'
import { AgentActivityView, PendingOutputView, StreamingTurnView } from './output/StreamingViews'

export type AgentConversationProps = {
    submissionRevision: number
    agent: SessionAgent
    history: ReadyAgentHistory
    agentDirectory?: AgentDirectory
    streamingOutput: AgentStreamingOutput | null
    showApprovalGate?: boolean
    busy: boolean
    onOpenSubagent?: (id: string) => void
    onLoadEarlier: () => Promise<void>
    onRetryHistory: () => Promise<void>
    composer: ReactNode
}

type ScrollAnchor = {
    offset: number
    topDelta: number
    scrollHeight: number
}

/**
 * 单 Agent 唯一 L2 滚动容器：
 * - 向上翻页前记录首条可见 [data-entry-offset] 的偏移，在 useLayoutEffect 中绘制前补偿 scrollTop 实现零跳动保活；
 * - 仅在用户新提交、切换代理或原本贴底时自动滚动到底部，向上翻阅期间绝不强制拉回底部。
 */
export function AgentConversation({
    submissionRevision,
    agent,
    history,
    agentDirectory,
    streamingOutput,
    showApprovalGate = false,
    busy,
    onOpenSubagent,
    onLoadEarlier,
    onRetryHistory,
    composer,
}: AgentConversationProps) {
    const threadRef = useRef<HTMLDivElement>(null)
    const followingOutputRef = useRef(true)
    const previousViewRef = useRef('')
    const previousSubmissionRevisionRef = useRef(submissionRevision)
    const pendingAnchorRef = useRef<ScrollAnchor | null>(null)
    const [showScrollButton, setShowScrollButton] = useState(false)

    const viewKey = `${agent.sessionId}:${agent.id}`
    const active = Boolean(agent.run.activeRunId)
    const hasStreamingTurns = Boolean(streamingOutput && streamingOutput.turns.length > 0)
    const nonTurnReq = streamingOutput?.activeNonTurnRequest
    const liveToolsByCallId = streamingOutput?.liveToolsByCallId ?? null
    const waitingForOutput = active && !busy && !hasStreamingTurns && !nonTurnReq

    const threadEmpty = history.entries.length === 0
        && !hasStreamingTurns
        && !nonTurnReq
        && !waitingForOutput
        && !history.earlierError
        && !agent.run.uncommittedExit

    const captureAnchorAndLoadEarlier = useCallback(() => {
        const thread = threadRef.current
        if (thread) {
            followingOutputRef.current = false
            const containerRect = thread.getBoundingClientRect()
            const nodes = thread.querySelectorAll<HTMLElement>('[data-entry-offset]')
            let anchor: ScrollAnchor | null = null
            for (const node of nodes) {
                const rect = node.getBoundingClientRect()
                if (rect.bottom >= containerRect.top) {
                    const offsetAttr = Number(node.dataset.entryOffset)
                    if (Number.isFinite(offsetAttr)) {
                        anchor = {
                            offset: offsetAttr,
                            topDelta: rect.top - containerRect.top,
                            scrollHeight: thread.scrollHeight,
                        }
                        break
                    }
                }
            }
            if (!anchor) {
                anchor = { offset: -1, topDelta: 0, scrollHeight: thread.scrollHeight }
            }
            pendingAnchorRef.current = anchor
        }
        void onLoadEarlier()
    }, [onLoadEarlier])

    useLayoutEffect(() => {
        const thread = threadRef.current
        if (!thread) return

        // 优先处理向上翻页后的锚点保活补偿（在浏览器绘制前同步修正，杜绝跳动）。
        const anchor = pendingAnchorRef.current
        if (anchor && !history.loadingEarlier) {
            pendingAnchorRef.current = null
            if (anchor.offset >= 0) {
                const target = thread.querySelector<HTMLElement>(`[data-entry-offset="${anchor.offset}"]`)
                if (target) {
                    const containerRect = thread.getBoundingClientRect()
                    const newTopDelta = target.getBoundingClientRect().top - containerRect.top
                    thread.scrollTop += newTopDelta - anchor.topDelta
                    return
                }
            }
            const heightDelta = thread.scrollHeight - anchor.scrollHeight
            if (heightDelta > 0) {
                thread.scrollTop += heightDelta
            }
            return
        }

        const switchingView = previousViewRef.current !== viewKey
        const justSent = previousSubmissionRevisionRef.current !== submissionRevision
        previousSubmissionRevisionRef.current = submissionRevision
        if (!switchingView && !justSent && !followingOutputRef.current) return
        thread.scrollTo({ top: thread.scrollHeight, behavior: 'auto' })
        followingOutputRef.current = true
        previousViewRef.current = viewKey
    }, [viewKey, submissionRevision, history.entries, history.loadingEarlier, streamingOutput, waitingForOutput, agent.run.uncommittedExit])

    useLayoutEffect(() => {
        const thread = threadRef.current
        if (!thread) return
        const observer = new MutationObserver(() => {
            if (followingOutputRef.current && !pendingAnchorRef.current) {
                thread.scrollTop = thread.scrollHeight
            }
        })
        observer.observe(thread, { childList: true, characterData: true, subtree: true })
        return () => observer.disconnect()
    }, [viewKey])

    const updateOutputFollowing = useCallback(() => {
        const thread = threadRef.current
        if (!thread) return
        const distanceFromBottom = thread.scrollHeight - thread.scrollTop - thread.clientHeight
        followingOutputRef.current = distanceFromBottom <= 24
        setShowScrollButton(distanceFromBottom > 100)
    }, [])

    const scrollToBottom = useCallback(() => {
        const thread = threadRef.current
        if (!thread) return
        thread.scrollTo({ top: thread.scrollHeight, behavior: 'smooth' })
        followingOutputRef.current = true
        setShowScrollButton(false)
    }, [])

    const handleRetryHistory = useCallback(() => {
        void onRetryHistory()
    }, [onRetryHistory])

    return (
        <div className="agent-conversation">
            <div className="message-thread-container">
                <div
                    className={`message-thread thread ${threadEmpty ? 'empty' : ''}`}
                    ref={threadRef}
                    onScroll={updateOutputFollowing}
                >
                    {threadEmpty ? (
                        <div className="message-empty" role="status">
                            <div className="message-empty-content">
                                <div className="message-empty-icon" aria-hidden="true">
                                    {agent.role === 'subagent'
                                        ? <Bot size={24} strokeWidth={1.6} />
                                        : <MessageSquare size={24} strokeWidth={1.6} />}
                                </div>
                                <h3 className="message-empty-title">
                                    {agent.role === 'subagent' ? `${agent.name} 暂无输出记录` : '开始新对话'}
                                </h3>
                                <p className="message-empty-text">
                                    {agent.role === 'subagent'
                                        ? '子代理由主代理委派启动，使用独立的只读工具上下文。开始执行后，思考过程、工具活动与汇报会展示在这里。'
                                        : `向 ${agent.name} 发送任务开始执行；执行期间可随时审批高风险操作或中止任务。`}
                                </p>
                            </div>
                        </div>
                    ) : (
                        <EntryHistory
                            entries={history.entries}
                            agentName={agent.name}
                            agentDirectory={agentDirectory}
                            sessionId={agent.sessionId}
                            activeRunId={agent.run.activeRunId}
                            liveToolsByCallId={liveToolsByCallId}
                            hasEarlier={history.hasMore}
                            historyLoading={history.loadingEarlier}
                            historyError={history.earlierError}
                            onLoadEarlier={captureAnchorAndLoadEarlier}
                            onRetryHistory={handleRetryHistory}
                            onOpenSubagent={onOpenSubagent}
                        />
                    )}

                    {nonTurnReq && active && (
                        <AgentActivityView
                            kind="waiting"
                            label={nonTurnReq.stage === 'summary' ? '正在自动压缩上下文摘要' : '正在进行自动风险审核'}
                        />
                    )}

                    {streamingOutput?.turns.map((turn, index) => (
                        <ErrorBoundary
                            key={`${streamingOutput.runId}:${turn.turnId}`}
                            resetKeys={[streamingOutput.runId, turn.turnId]}
                            onError={(error, info) => {
                                console.error(
                                    '实时输出回合渲染失败。',
                                    { sessionId: agent.sessionId, runId: streamingOutput.runId, turnId: turn.turnId },
                                    error,
                                    info,
                                )
                            }}
                            fallback={({ reset }) => (
                                <article className="message">
                                    <RenderFallback
                                        compact
                                        title="当前实时输出显示异常"
                                        description="本轮实时输出发生意外的界面渲染异常，历史记录与任务输入不受影响。"
                                        onRetry={reset}
                                    />
                                </article>
                            )}
                        >
                            <StreamingTurnView
                                agentName={agent.name}
                                agentDirectory={agentDirectory}
                                runId={streamingOutput.runId}
                                turn={turn}
                                runStartedAt={agent.run.activeRunId === streamingOutput.runId ? agent.run.startedAt : undefined}
                                active={active && index === streamingOutput.turns.length - 1}
                                sessionId={agent.sessionId}
                                continuation={index > 0}
                                hasContinuation={index < streamingOutput.turns.length - 1}
                                onOpenSubagent={onOpenSubagent}
                            />
                        </ErrorBoundary>
                    ))}

                    {waitingForOutput && (
                        <PendingOutputView agentName={agent.name} runStartedAt={agent.run.startedAt} />
                    )}

                    {agent.run.uncommittedExit && (
                        <UncommittedExitBanner failure={agent.run.uncommittedExit} />
                    )}
                </div>

                {showScrollButton && (
                    <button
                        className="scroll-to-bottom-button"
                        type="button"
                        title="滚动到底部"
                        aria-label="滚动到底部"
                        onClick={scrollToBottom}
                    >
                        <ArrowDown size={18} strokeWidth={2} aria-hidden="true" />
                    </button>
                )}
            </div>

            {showApprovalGate && <ApprovalGate />}
            {composer}
        </div>
    )
}
