import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { useQueries } from '@tanstack/react-query'
import { Activity, AlertCircle, ArrowLeft, Bot, LayoutGrid, Square, X } from 'lucide-react'
import { AsyncStateView, type AsyncViewState } from '../../components/ui'
import { formatRunFailure, type AgentTotals } from '../../api'
import type { AgentStreamingOutput } from '../run/streaming'
import type { AgentHistory, SessionAgent } from '../session/applySessionEvent'
import { outputOptions, type SessionAddress } from '../session/sessionQueries'
import { RunDuration } from '../timing/DurationLabel'
import { AgentConversation } from './AgentConversation'
import { combineAgentTotals, formatUsageSummary } from './modelUsage'
import type { AgentDirectory } from './types'
import { OutputStatus } from './output/OutputStatus'
import type { ToolStatus } from './output/tools/definition'

type OverviewFilter = 'all' | 'active' | 'issue' | 'done'

export type SubagentDeckProps = {
    subagents: SessionAgent[]
    address: SessionAddress
    agentDirectory?: AgentDirectory
    activeView: 'overview' | string
    inspectedSubagent: SessionAgent | null
    inspectedHistory?: AgentHistory
    stoppingAgentIds: ReadonlySet<string>
    disabled?: boolean
    onSelectOverview: () => void
    onSelectSubagent: (id: string) => void
    onCloseDeck: () => void
    onStopSubagent: (agentId: string, runId: string) => void
    onLoadEarlier: () => Promise<void>
    onRetryHistory: () => Promise<void>
}

function subagentTone(agent: SessionAgent): { kind: 'live' | 'fail' | 'done'; status: ToolStatus; label: string } {
    if (agent.run.activeRunId || agent.run.status === 'executing' || agent.run.status === 'waiting') {
        return { kind: 'live', status: 'running', label: '执行中' }
    }
    if (agent.run.uncommittedExit) {
        return { kind: 'fail', status: 'unknown', label: '未确认落盘' }
    }
    if (agent.run.status === 'failed' || agent.run.lastOutcome === 'failed') {
        return { kind: 'fail', status: 'failed', label: '失败' }
    }
    if (agent.run.status === 'interrupted' || agent.run.lastOutcome === 'interrupted') {
        return { kind: 'fail', status: 'cancelled', label: '已中止' }
    }
    if (agent.run.lastOutcome === 'completed') {
        return { kind: 'done', status: 'completed', label: '已完成' }
    }
    return { kind: 'done', status: 'info', label: '已结束' }
}

function priorityRank(agent: SessionAgent): number {
    const tone = subagentTone(agent).kind
    if (tone === 'live') return 0
    if (tone === 'fail') return 1
    return 2
}

function summarizeSubagentActivity(
    agent: SessionAgent,
    history?: AgentHistory,
    streaming?: AgentStreamingOutput,
): string {
    if (streaming) {
        const lastTurn = streaming.turns.at(-1)
        if (lastTurn) {
            for (let i = lastTurn.segments.length - 1; i >= 0; i -= 1) {
                const seg = lastTurn.segments[i]
                if (seg.kind === 'tool') return `调用工具 ${seg.name}`
                if (seg.kind === 'text' && seg.text.trim()) return seg.text.trim().slice(0, 88)
            }
        }
    }
    if (agent.run.uncommittedExit) return '任务已退出但终态未确认落盘'
    if (agent.run.lastError) return formatRunFailure(agent.run.lastError)
    const entries = history?.status === 'ready' ? history.entries : []
    if (entries.length > 0) {
        for (let i = entries.length - 1; i >= 0; i -= 1) {
            const entry = entries[i]
            if (entry.kind === 'message' && entry.role === 'assistant') {
                const text = entry.content.filter((b) => b.kind === 'text').map((b) => b.text).join('').trim()
                if (text) return text.replace(/\s+/g, ' ').slice(0, 96)
            }
        }
    }
    if (agent.run.activeRunId) return '正在独立只读上下文中执行委派任务'
    if (agent.run.lastOutcome === 'completed') return '已完成委派任务，点击按需加载完整历史'
    return '点击查看独立上下文记录'
}

/**
 * 纯监控、按需懒加载的可收起子代理面板：
 * - 零审批入口、零输入框（子代理仅持只读免审批工具）；
 * - 总览直接消费冷加载探针返回的 baseTotal + activeRunProgress，零额外历史正文 RPC；
 * - 点选历史子代理时经 AsyncStateView 呈现懒加载状态与失败重试，并对运行中单子代理提供独立停止。
 */
export function SubagentDeck({
    subagents,
    address,
    agentDirectory,
    activeView,
    inspectedSubagent,
    inspectedHistory,
    stoppingAgentIds,
    disabled = false,
    onSelectOverview,
    onSelectSubagent,
    onCloseDeck,
    onStopSubagent,
    onLoadEarlier,
    onRetryHistory,
}: SubagentDeckProps) {
    const live = subagents.filter((agent) => agent.run.activeRunId)
    const outputs = useQueries({ queries: live.map((agent) => outputOptions(address, agent.id)) })
    const streamingOutputs = Object.fromEntries(live.map(({ id }, i) => [id, outputs[i].data ?? undefined]))
    const historyByAgentId = inspectedSubagent ? { [inspectedSubagent.id]: inspectedHistory } : {}
    const [ovFilter, setOvFilter] = useState<OverviewFilter>('all')
    const [rosterOpen, setRosterOpen] = useState(false)
    const railRef = useRef<HTMLDivElement>(null)

    const sortedSubagents = useMemo(() => Array.from(subagents).sort((left, right) => {
        const rankDiff = priorityRank(left) - priorityRank(right)
        if (rankDiff !== 0) return rankDiff
        const leftAt = left.run.startedAt ?? left.createdAt ?? ''
        const rightAt = right.run.startedAt ?? right.createdAt ?? ''
        return leftAt.localeCompare(rightAt)
    }), [subagents])

    const totalsByAgent = useMemo<Record<string, AgentTotals>>(
        () => Object.fromEntries(sortedSubagents.map((item) => [item.id, combineAgentTotals(item.stats.baseTotal, item.stats.activeRunProgress)])),
        [sortedSubagents],
    )

    useEffect(() => {
        const rail = railRef.current
        if (!rail) return
        const handleWheel = (event: WheelEvent) => {
            if (Math.abs(event.deltaY) > Math.abs(event.deltaX) && rail.scrollWidth > rail.clientWidth) {
                rail.scrollLeft += event.deltaY
                event.preventDefault()
            }
        }
        rail.addEventListener('wheel', handleWheel, { passive: false })
        return () => rail.removeEventListener('wheel', handleWheel)
    }, [])

    const handleEscape = useEffectEvent((event: KeyboardEvent) => {
        if (event.key !== 'Escape' || event.defaultPrevented) return
        if (rosterOpen) {
            setRosterOpen(false)
            return
        }
        if (activeView !== 'overview') {
            onSelectOverview()
        }
    })

    useEffect(() => {
        window.addEventListener('keydown', handleEscape)
        return () => window.removeEventListener('keydown', handleEscape)
    }, [])

    const counts = useMemo(() => {
        let done = 0
        let live = 0
        let fail = 0
        for (const item of sortedSubagents) {
            const tone = subagentTone(item).kind
            if (tone === 'live') live += 1
            else if (tone === 'fail') fail += 1
            else done += 1
        }
        return { total: sortedSubagents.length, done, live, fail }
    }, [sortedSubagents])

    const filteredSubagents = useMemo(() => sortedSubagents.filter((item) => {
        const tone = subagentTone(item).kind
        if (ovFilter === 'active') return tone === 'live'
        if (ovFilter === 'issue') return tone === 'fail'
        if (ovFilter === 'done') return tone === 'done'
        return true
    }), [sortedSubagents, ovFilter])

    const activeGroup = useMemo(() => filteredSubagents.filter((item) => subagentTone(item).kind !== 'done'), [filteredSubagents])
    const doneGroup = useMemo(() => filteredSubagents.filter((item) => subagentTone(item).kind === 'done'), [filteredSubagents])
    const failedAgents = useMemo(() => sortedSubagents.filter((item) => subagentTone(item).kind === 'fail'), [sortedSubagents])
    const totalToolCalls = useMemo(
        () => sortedSubagents.reduce((sum, item) => sum + (totalsByAgent[item.id]?.toolCalls ?? 0), 0),
        [sortedSubagents, totalsByAgent],
    )

    const showingDetail = activeView !== 'overview' && inspectedSubagent !== null
    const inspectedTone = inspectedSubagent ? subagentTone(inspectedSubagent) : null
    const inspectedTotals = inspectedSubagent ? totalsByAgent[inspectedSubagent.id] : undefined
    const inspectedUsage = inspectedTotals
        ? formatUsageSummary(inspectedTotals.usage, inspectedTotals.modelRequests, `${inspectedSubagent?.name} 独立累计用量`)
        : null
    const inspectedRunId = inspectedSubagent?.run.activeRunId
    const inspectedStopping = Boolean(inspectedSubagent && stoppingAgentIds.has(inspectedSubagent.id))

    const openAgent = useCallback((id: string) => {
        setRosterOpen(false)
        onSelectSubagent(id)
    }, [onSelectSubagent])

    const totalDenom = Math.max(1, counts.total)
    const donePct = Math.round((counts.done / totalDenom) * 100)

    const renderSubagentRow = (agent: SessionAgent, compact: boolean) => {
        const tone = subagentTone(agent)
        const totals = totalsByAgent[agent.id]
        const usage = formatUsageSummary(totals.usage, totals.modelRequests, `${agent.name} 独立累计用量`)
        const agentHistory = historyByAgentId[agent.id]
        const activity = summarizeSubagentActivity(agent, agentHistory, streamingOutputs[agent.id])
        const isStopping = stoppingAgentIds.has(agent.id)
        const activeRunId = agent.run.activeRunId

        return (
            <div className={`deck-tl-row ${compact ? 'is-compact' : ''}`} key={agent.id}>
                <button
                    className="deck-tl-row-main"
                    type="button"
                    onClick={() => openAgent(agent.id)}
                >
                    <div className="deck-tl-info">
                        <div className="deck-tl-info-top">
                            <span className={`deck-dot is-${tone.kind}`} aria-hidden="true" />
                            <span className="deck-tl-name">{agent.name}</span>
                            <span className={`deck-tag is-${tone.kind}`}>{tone.label}</span>
                            {agentHistory?.status !== 'ready' && !activeRunId && (
                                <span className="deck-tl-lazy-tag">按需加载</span>
                            )}
                        </div>
                        <div className="deck-tl-sub" title={activity}>{activity}</div>
                        <div className="deck-tl-meta" title={usage.details}>
                            <span>{totals.turns} 轮 · {totals.toolCalls} 工具</span>
                            <span aria-hidden="true">·</span>
                            <span>输入 {usage.inputLabel}</span>
                            <span>输出 {usage.outputLabel}</span>
                            {usage.cacheRate !== null && <span className="deck-tl-cache">缓存 {usage.cacheRate}%</span>}
                        </div>
                    </div>
                </button>
                {activeRunId && (
                    <button
                        className="subagent-stop-button deck-row-stop"
                        type="button"
                        disabled={disabled || isStopping}
                        aria-label={`停止子代理 ${agent.name}`}
                        title={`停止子代理 ${agent.name}`}
                        onClick={() => onStopSubagent(agent.id, activeRunId)}
                    >
                        <Square size={11} strokeWidth={2} aria-hidden="true" />
                        <span>{isStopping ? '停止中' : '停止'}</span>
                    </button>
                )}
            </div>
        )
    }

    const detailBodyState: AsyncViewState = !inspectedSubagent
        ? { status: 'empty' }
        : !inspectedHistory || inspectedHistory.status === 'loading'
            ? {
                status: 'loading',
                label: '按需加载子代理历史中',
            }
            : inspectedHistory.status === 'error'
                ? {
                    status: 'error',
                    title: '无法加载子代理历史',
                    error: inspectedHistory.error,
                    onRetry: () => void onRetryHistory(),
                    retryLabel: '重试加载',
                }
                : { status: 'ready' }

    return (
        <aside className="workbench-sheet right-sheet subagent-deck" aria-label="子代理协作总览与只读详情">
            <div className="deck-top-rail">
                <button
                    className={`deck-overview-tab ${!showingDetail ? 'is-active' : ''}`}
                    type="button"
                    aria-current={!showingDetail ? 'page' : undefined}
                    onClick={() => { setRosterOpen(false); onSelectOverview() }}
                >
                    <Activity size={13} strokeWidth={2} aria-hidden="true" />
                    <span>总览</span>
                    <span className="deck-tab-count">{counts.done}/{counts.total}</span>
                </button>

                <span className="deck-rail-divider" aria-hidden="true" />

                <div className="deck-tabs-rail" ref={railRef} role="tablist" aria-label="子代理切换轨">
                    {sortedSubagents.map((agent) => {
                        const tone = subagentTone(agent)
                        const isSelected = showingDetail && inspectedSubagent?.id === agent.id
                        return (
                            <button
                                className={`deck-agent-tab ${isSelected ? 'is-active' : ''}`}
                                key={agent.id}
                                type="button"
                                role="tab"
                                aria-selected={isSelected}
                                onClick={() => openAgent(agent.id)}
                            >
                                <span className={`deck-dot is-${tone.kind}`} aria-hidden="true" />
                                <span className="deck-agent-tab-name">{agent.name}</span>
                                {tone.kind === 'fail' && (
                                    <span className="deck-agent-tab-flag is-fail">{tone.label}</span>
                                )}
                            </button>
                        )
                    })}
                </div>

                <button
                    className={`deck-roster-trigger ${rosterOpen ? 'is-open' : ''}`}
                    type="button"
                    aria-expanded={rosterOpen}
                    aria-label={`展开全部 ${counts.total} 个子代理`}
                    onClick={() => setRosterOpen((open) => !open)}
                >
                    <LayoutGrid size={13} strokeWidth={1.9} aria-hidden="true" />
                    <span>全部 {counts.total}</span>
                </button>
                <button
                    className="icon-button deck-close-button"
                    type="button"
                    title="收起右侧子代理面板"
                    aria-label="收起右侧子代理面板"
                    onClick={() => { setRosterOpen(false); onCloseDeck() }}
                >
                    <X size={14} strokeWidth={1.9} aria-hidden="true" />
                </button>
            </div>

            {rosterOpen && (
                <div className="deck-roster-popover" role="dialog" aria-label="全部子代理快速直达">
                    <div className="deck-roster-head">
                        <strong>全部子代理 ({counts.total})</strong>
                        <button
                            className="icon-button"
                            type="button"
                            aria-label="关闭子代理列表"
                            onClick={() => setRosterOpen(false)}
                        >
                            <X size={14} strokeWidth={1.9} aria-hidden="true" />
                        </button>
                    </div>
                    <div className="deck-roster-grid">
                        {sortedSubagents.map((agent) => {
                            const tone = subagentTone(agent)
                            const totals = totalsByAgent[agent.id]
                            const usage = formatUsageSummary(totals.usage, totals.modelRequests)
                            const isSelected = showingDetail && inspectedSubagent?.id === agent.id
                            return (
                                <button
                                    className={`deck-roster-card ${isSelected ? 'is-active' : ''}`}
                                    key={agent.id}
                                    type="button"
                                    onClick={() => openAgent(agent.id)}
                                >
                                    <div className="deck-roster-card-top">
                                        <span className="deck-roster-card-name">
                                            <span className={`deck-dot is-${tone.kind}`} aria-hidden="true" />
                                            <span>{agent.name}</span>
                                        </span>
                                        <span className={`deck-tag is-${tone.kind}`}>{tone.label}</span>
                                    </div>
                                    <div className="deck-roster-card-sub">
                                        {summarizeSubagentActivity(agent, historyByAgentId[agent.id], streamingOutputs[agent.id])}
                                    </div>
                                    <div className="deck-roster-card-usage" title={usage.details}>
                                        输入 {usage.inputLabel} · 输出 {usage.outputLabel}
                                        {usage.cacheRate !== null ? ` · 缓存 ${usage.cacheRate}%` : ''}
                                    </div>
                                </button>
                            )
                        })}
                    </div>
                </div>
            )}

            {showingDetail && inspectedSubagent && inspectedTone && inspectedTotals ? (
                <div className="deck-detail-shell">
                    <div className="deck-detail-header">
                        <div className="deck-detail-row">
                            <div className="deck-detail-identity">
                                <button className="quiet-button deck-back-button" type="button" onClick={onSelectOverview}>
                                    <ArrowLeft size={13} strokeWidth={1.9} aria-hidden="true" />
                                    <span>总览</span>
                                </button>
                                <span className="deck-rail-divider" aria-hidden="true" />
                                <span className={`deck-dot is-${inspectedTone.kind}`} aria-hidden="true" />
                                <strong className="deck-detail-name">{inspectedSubagent.name}</strong>
                                <OutputStatus status={inspectedTone.status} label={inspectedTone.label} />
                            </div>
                            <div className="deck-detail-actions">
                                <span className="deck-detail-metrics">
                                    {inspectedTotals.turns} 轮 · {inspectedTotals.toolCalls} 工具
                                    {inspectedSubagent.run.activeRunId && inspectedSubagent.run.startedAt && (
                                        <> · <RunDuration startedAt={inspectedSubagent.run.startedAt} label="" /></>
                                    )}
                                </span>
                                {inspectedRunId && (
                                    <button
                                        className="subagent-stop-button"
                                        type="button"
                                        disabled={disabled || inspectedStopping}
                                        onClick={() => onStopSubagent(inspectedSubagent.id, inspectedRunId)}
                                    >
                                        <Square size={11} strokeWidth={2} aria-hidden="true" />
                                        <span>{inspectedStopping ? '停止中' : '停止'}</span>
                                    </button>
                                )}
                            </div>
                        </div>
                        {inspectedUsage && (
                            <div className="usage-inline deck-detail-usage" title={inspectedUsage.details}>
                                <span>独立用量 <strong>{inspectedUsage.totalLabel}</strong></span>
                                <span>输入 {inspectedUsage.inputLabel}</span>
                                <span>输出 {inspectedUsage.outputLabel}</span>
                                {inspectedUsage.cacheRate !== null && (
                                    <span className="usage-cache-rate">缓存 {inspectedUsage.cacheRate}%</span>
                                )}
                                {(inspectedUsage.cacheReadLabel || inspectedUsage.cacheCreationLabel) && (
                                    <span className="usage-cache-detail">
                                        (缓存读 {inspectedUsage.cacheReadLabel ?? '未上报'} · 缓存写 {inspectedUsage.cacheCreationLabel ?? '未上报'})
                                    </span>
                                )}
                            </div>
                        )}
                    </div>

                    <div className="deck-detail-body">
                        <AsyncStateView state={detailBodyState}>
                            {inspectedHistory?.status === 'ready' && (
                                <AgentConversation
                                    key={`${inspectedSubagent.sessionId}:${inspectedSubagent.id}`}
                                    submissionRevision={0}
                                    agent={inspectedSubagent}
                                    history={inspectedHistory}
                                    agentDirectory={agentDirectory}
                                    streamingOutput={streamingOutputs[inspectedSubagent.id] || null}
                                    showApprovalGate={false}
                                    busy={disabled || inspectedStopping}
                                    onOpenSubagent={openAgent}
                                    onLoadEarlier={onLoadEarlier}
                                    onRetryHistory={onRetryHistory}
                                    composer={null}
                                />
                            )}
                        </AsyncStateView>
                    </div>

                    <footer className="workbench-sheet-footer deck-detail-footer">
                        <span className="deck-detail-footer-copy">
                            <Bot size={13} strokeWidth={1.8} aria-hidden="true" />
                            <span>只读委派上下文 · 按 Esc 返回总览</span>
                        </span>
                        <span className="deck-footer-metrics">
                            {inspectedTotals.toolCalls} 次工具调用
                        </span>
                    </footer>
                </div>
            ) : (
                <>
                    <div className="deck-overview-scroll">
                        <section className="deck-ribbon-card" aria-label="子代理总体进度">
                            <div className="deck-ribbon-top">
                                <div className="deck-ratio">
                                    <strong>{donePct}%</strong>
                                    <span>已完成 {counts.done} / {counts.total} 个子代理</span>
                                </div>
                                <span className="deck-elapsed">仅只读最小权限</span>
                            </div>

                            <div className="deck-seg-track" aria-hidden="true">
                                {counts.done > 0 && <span className="is-done" style={{ width: `${(counts.done / totalDenom) * 100}%` }} />}
                                {counts.live > 0 && <span className="is-live" style={{ width: `${(counts.live / totalDenom) * 100}%` }} />}
                                {counts.fail > 0 && <span className="is-fail" style={{ width: `${(counts.fail / totalDenom) * 100}%` }} />}
                            </div>

                            <div className="deck-stats-row">
                                <div className="deck-legend">
                                    <span><i className="deck-dot is-done" />已完成 {counts.done}</span>
                                    <span><i className="deck-dot is-live" />执行中 {counts.live}</span>
                                    {counts.fail > 0 && <span><i className="deck-dot is-fail" />异常/中止 {counts.fail}</span>}
                                </div>
                                <div className="deck-filters" role="group" aria-label="按状态筛选子代理">
                                    {([
                                        ['all', '全部'],
                                        ['active', '执行中'],
                                        ['issue', '异常'],
                                        ['done', '已完成'],
                                    ] as const).map(([key, label]) => (
                                        <button
                                            className={`deck-filter-chip ${ovFilter === key ? 'is-active' : ''}`}
                                            key={key}
                                            type="button"
                                            onClick={() => setOvFilter(key)}
                                        >
                                            {label}
                                        </button>
                                    ))}
                                </div>
                            </div>
                        </section>

                        {failedAgents.length > 0 && (
                            <section className="deck-alert-stack" aria-label="异常或中止的子代理">
                                {failedAgents.map((agent) => (
                                    <div className="deck-alert-card is-fail" key={`ov-fail-${agent.id}`}>
                                        <div className="deck-alert-copy">
                                            <strong>
                                                <AlertCircle size={13} strokeWidth={2} aria-hidden="true" />
                                                <span>{agent.name} {subagentTone(agent).label}</span>
                                            </strong>
                                            <p>
                                                {agent.run.uncommittedExit
                                                    ? formatRunFailure(agent.run.uncommittedExit)
                                                    : agent.run.lastError
                                                        ? formatRunFailure(agent.run.lastError)
                                                        : '运行未正常完成，点击查看完整历史与上下文。'}
                                            </p>
                                        </div>
                                        <button className="output-button" type="button" onClick={() => openAgent(agent.id)}>
                                            查看详情
                                        </button>
                                    </div>
                                ))}
                            </section>
                        )}

                        <section className="deck-tl-card" aria-label="子代理名册列表">
                            <div className="deck-tl-ruler">
                                <span>子代理名册（点击按需加载历史）</span>
                                <span>共 {filteredSubagents.length} 项</span>
                            </div>

                            {activeGroup.length > 0 && (
                                <>
                                    <div className="deck-tl-group">
                                        <span>活跃与异常 ({activeGroup.length})</span>
                                    </div>
                                    {activeGroup.map((agent) => renderSubagentRow(agent, false))}
                                </>
                            )}

                            {doneGroup.length > 0 && (
                                <>
                                    <div className="deck-tl-group">
                                        <span>已收尾 ({doneGroup.length})</span>
                                    </div>
                                    {doneGroup.map((agent) => renderSubagentRow(agent, true))}
                                </>
                            )}

                            {filteredSubagents.length === 0 && (
                                <p className="deck-tl-empty">当前筛选条件下没有子代理。</p>
                            )}
                        </section>
                    </div>

                    <footer className="workbench-sheet-footer deck-overview-footer">
                        <span>独立只读子代理监控（无审批）</span>
                        <span className="deck-footer-metrics">子代理累计 {totalToolCalls} 次工具调用</span>
                    </footer>
                </>
            )}
        </aside>
    )
}
