import type { ReactNode } from 'react'
import {
    ArrowUpRight,
    Ban,
    Check,
    ChevronRight,
    CircleAlert,
    Clock,
    ExternalLink,
    Inbox,
    LoaderCircle,
} from 'lucide-react'
import { formatRunFailure, type Failure } from '../../../../api'
import type { AgentDirectory } from '../../types'
import { CopyIconButton } from '../CopyIconButton'
import { MessageMarkdown } from '../MarkdownViews'
import { statusLabels } from '../OutputStatus'
import {
    defineStandaloneTool,
    isJsonObject,
    readString,
    readStringArray,
    type JsonObject,
    type RegisteredTool,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'

type WaitSubagentReport = {
    agentId: string
    outcome?: string
    final?: boolean
    text?: string
    error?: Failure
}

type StartSubagentToolModel = ToolPanelModel & {
    task: string
    definitionId: string
    allowedTools: string[]
    childId: string
    requestedName: string
}

type WaitSubagentToolModel = ToolPanelModel & {
    agentIds: string[]
    mode: 'all' | 'any'
    timedOut: boolean
    reports: WaitSubagentReport[]
}

type CancelSubagentToolModel = ToolPanelModel & {
    targetId: string
}

type ReportToMainToolModel = ToolPanelModel & {
    message: string
}

function resolveAgentName(id: string, agentDirectory?: AgentDirectory): string {
    return (id && agentDirectory?.[id]?.name) || id || '子代理'
}

function previewPlainText(markdown: string): string {
    return markdown
        .replace(/```[\s\S]*?```/g, '[代码片段]')
        .replace(/[#>*`]/g, '')
        .replace(/\s+/g, ' ')
        .trim()
}

function extractWaitReports(result: JsonObject): WaitSubagentReport[] {
    if (!Array.isArray(result.reports)) return []
    return result.reports.flatMap((entry): WaitSubagentReport[] => {
        if (!isJsonObject(entry)) return []
        const agentId = readString(entry, 'agentId')
        if (!agentId) return []
        const rawError = entry.error
        const error: Failure | undefined = isJsonObject(rawError) && typeof rawError.code === 'string'
            ? {
                code: rawError.code,
                params: isJsonObject(rawError.params) ? rawError.params : undefined,
            }
            : undefined
        const text = readString(entry, 'text').trim() || readString(entry, 'message').trim() || undefined
        return [{
            agentId,
            outcome: readString(entry, 'outcome') || undefined,
            final: typeof entry.final === 'boolean' ? entry.final : undefined,
            text,
            error,
        }]
    })
}

function reportBadge(report: WaitSubagentReport): { label: string; tone: 'done' | 'accent' | 'fail' } {
    if (report.outcome === 'failed' || report.error) return { label: '执行失败', tone: 'fail' }
    if (report.outcome === 'interrupted') return { label: '已中止', tone: 'fail' }
    if (report.final) return { label: '最终交付', tone: 'done' }
    return { label: '阶段进展', tone: 'accent' }
}

function parseStartSubagent(base: ToolBaseState): StartSubagentToolModel {
    const label = '委派子代理'
    const result = base.resultObj ?? {}
    const task = readString(base.inputObj, 'task').trim()
    const definitionId = readString(base.inputObj, 'definitionId')
    const allowedTools = readStringArray(base.inputObj, 'allowedTools')
    const childId = readString(result, 'agentId')
    const requestedName = readString(base.inputObj, 'name')
    const normalizedTask = task.replace(/\s+/g, ' ')
    const summary = normalizedTask
        ? (allowedTools.length > 0 ? `[${allowedTools.join(', ')}] ${normalizedTask}` : normalizedTask)
        : label

    return {
        name: base.name || 'start_subagent',
        label,
        summary,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        task,
        definitionId,
        allowedTools,
        childId,
        requestedName,
    }
}

function parseWaitSubagent(base: ToolBaseState): WaitSubagentToolModel {
    const label = '等待子代理'
    const result = base.resultObj ?? {}
    const agentIds = readStringArray(base.inputObj, 'agentIds')
    const fallbackIds = agentIds.length > 0 ? agentIds : readStringArray(base.inputObj, 'ids')
    const mode: 'all' | 'any' = readString(base.inputObj, 'mode') === 'all' ? 'all' : 'any'
    const reports = extractWaitReports(result)
    const timedOut = !base.error && base.hasResult && result.status === 'timed_out'
    const baseSummary = `等待 ${fallbackIds.length} 个子代理 · ${mode === 'all' ? '全部' : '任一'}`

    return {
        name: base.name || 'wait_subagent',
        label,
        summary: timedOut ? `${baseSummary} · 等待超时` : baseSummary,
        status: timedOut ? 'info' : base.status,
        statusLabel: timedOut ? '等待超时' : base.statusLabel,
        notice: timedOut ? '等待到达超时上限，尚未结束的子代理会继续运行。' : base.notice,
        error: base.error,
        hasResult: base.hasResult,
        agentIds: fallbackIds,
        mode,
        timedOut,
        reports,
    }
}

function parseCancelSubagent(base: ToolBaseState): CancelSubagentToolModel {
    const label = '取消子代理'
    const targetId = readString(base.inputObj, 'agentId') || readString(base.inputObj, 'id')
    return {
        name: base.name || 'cancel_subagent',
        label,
        summary: targetId ? `取消 ${targetId}` : label,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        targetId,
    }
}

function parseReportToMain(base: ToolBaseState): ReportToMainToolModel {
    const label = '向主代理汇报'
    const message = readString(base.inputObj, 'text').trim() || readString(base.inputObj, 'message').trim()
    return {
        name: base.name || 'report_to_main',
        label,
        summary: message ? message.replace(/\s+/g, ' ') : label,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        message,
    }
}

function StartSubagentCard({
    model,
    duration,
    agentDirectory,
    onOpenSubagent,
}: {
    model: StartSubagentToolModel
    duration?: ReactNode
    agentDirectory?: AgentDirectory
    onOpenSubagent?: (id: string) => void
}) {
    const { task, definitionId, allowedTools, childId, requestedName } = model
    const agentName = childId ? resolveAgentName(childId, agentDirectory) : requestedName
    const canInspect = Boolean(childId && onOpenSubagent)
    const failed = Boolean(model.error) || model.status === 'failed' || model.status === 'blocked'
    const live = model.status === 'running'
    const errorMessage = failed ? model.notice : ''

    return (
        <div className={`handoff-card ${failed ? 'is-fail' : live ? 'is-live' : ''}`}>
            <div className="handoff-head">
                <div className="handoff-route">
                    <span className={`handoff-pill ${failed ? 'is-fail' : live ? 'is-live' : 'is-accent'}`}>
                        {live
                            ? <LoaderCircle className="is-spinning" size={12} aria-hidden="true" />
                            : <ArrowUpRight size={12} strokeWidth={2} aria-hidden="true" />}
                        <span>委派子代理</span>
                    </span>
                    {agentName && <span className="handoff-agent-name" title={childId || agentName}>{agentName}</span>}
                    {definitionId && <code className="handoff-chip">{definitionId}</code>}
                    <span className={`handoff-tag ${failed ? 'is-fail' : live ? 'is-live' : 'is-done'}`}>
                        {failed ? (model.statusLabel || '委派失败') : live ? '启动中' : '已派发'}
                    </span>
                </div>
                <div className="handoff-actions">
                    {duration && <span className="handoff-time">{duration}</span>}
                    {canInspect && onOpenSubagent && (
                        <button className="handoff-jump" type="button" onClick={() => onOpenSubagent(childId)}>
                            <span>查看子代理</span>
                            <ExternalLink size={11} strokeWidth={1.9} aria-hidden="true" />
                        </button>
                    )}
                </div>
            </div>
            <div className="handoff-body">
                {task && <p className="handoff-task-text">{task}</p>}
                {errorMessage && (
                    <div className="message-error-box handoff-error-inline" role="alert">
                        <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                        <span>{errorMessage}</span>
                    </div>
                )}
                {allowedTools.length > 0 && (
                    <div className="handoff-meta-row">
                        <div className="handoff-chips">
                            <span className="handoff-meta-label">授权只读工具</span>
                            {allowedTools.map((item) => <code className="handoff-chip" key={item}>{item}</code>)}
                        </div>
                    </div>
                )}
            </div>
        </div>
    )
}

function ReportToMainCard({
    model,
    duration,
    sessionId,
}: {
    model: ReportToMainToolModel
    duration?: ReactNode
    sessionId?: string
}) {
    const message = model.message
    const failed = Boolean(model.error) || model.status === 'failed'
    const live = model.status === 'running'

    return (
        <div className={`handoff-card is-incoming ${failed ? 'is-fail' : live ? 'is-live' : ''}`}>
            <div className="handoff-head">
                <div className="handoff-route">
                    <span className={`handoff-pill ${failed ? 'is-fail' : 'is-done'}`}>
                        <ArrowUpRight size={12} strokeWidth={2} aria-hidden="true" />
                        <span>向主代理汇报进展</span>
                    </span>
                    <span className={`handoff-tag ${failed ? 'is-fail' : live ? 'is-live' : 'is-done'}`}>
                        {failed ? '汇报失败' : live ? '投递中' : '已送达'}
                    </span>
                </div>
                <div className="handoff-actions">
                    {duration && <span className="handoff-time">{duration}</span>}
                </div>
            </div>
            <div className="handoff-body">
                {message
                    ? <MessageMarkdown content={message} sessionId={sessionId} />
                    : <p className="output-muted">无汇报正文</p>}
                {failed && model.notice && (
                    <div className="message-error-box handoff-error-inline" role="alert">
                        <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                        <span>{model.notice}</span>
                    </div>
                )}
            </div>
        </div>
    )
}

function WaitSubagentCard({
    model,
    duration,
    agentDirectory,
    sessionId,
    onOpenSubagent,
}: {
    model: WaitSubagentToolModel
    duration?: ReactNode
    agentDirectory?: AgentDirectory
    sessionId?: string
    onOpenSubagent?: (id: string) => void
}) {
    const ids = model.agentIds
    const modeLabel = model.mode === 'all' ? '全部完成' : '任一汇报'
    const reports = model.reports
    const timedOut = model.timedOut
    const failed = Boolean(model.error)
    const live = model.status === 'running'

    return (
        <div className="handoff-wait-bundle">
            <div className={`handoff-strip ${failed ? 'is-fail' : live ? 'is-live' : timedOut ? 'is-warn' : ''}`}>
                <div className="handoff-strip-main">
                    <div className="handoff-strip-left">
                        {live ? (
                            <LoaderCircle className="is-spinning handoff-strip-icon" size={13} aria-hidden="true" />
                        ) : failed ? (
                            <CircleAlert className="handoff-strip-icon" size={13} aria-hidden="true" />
                        ) : (
                            <Clock className="handoff-strip-icon" size={13} aria-hidden="true" />
                        )}
                        <span className="handoff-strip-label">
                            {live
                                ? `等待子代理（${modeLabel}）`
                                : timedOut
                                    ? `等待超时（${modeLabel}，子代理仍在继续运行）`
                                    : `已汇合子代理汇报（${modeLabel}）`}
                        </span>
                        <div className="handoff-strip-pills">
                            {ids.map((id) => {
                                const name = resolveAgentName(id, agentDirectory)
                                const report = reports.find((item) => item.agentId === id)
                                const badge = report ? reportBadge(report) : null
                                const dotClass = badge
                                    ? (badge.tone === 'fail' ? 'is-fail' : badge.tone === 'done' ? 'is-done' : 'is-live')
                                    : live || timedOut
                                        ? 'is-live'
                                        : 'is-done'
                                return onOpenSubagent ? (
                                    <button
                                        className="handoff-agent-pill"
                                        type="button"
                                        key={id}
                                        title={`查看 ${name}`}
                                        onClick={() => onOpenSubagent(id)}
                                    >
                                        <span className={`deck-dot ${dotClass}`} aria-hidden="true" />
                                        <span>{name}</span>
                                        {badge && <span className="handoff-agent-pill-state">{badge.label}</span>}
                                    </button>
                                ) : (
                                    <span className="handoff-agent-pill" key={id}>
                                        <span className={`deck-dot ${dotClass}`} aria-hidden="true" />
                                        <span>{name}</span>
                                        {badge && <span className="handoff-agent-pill-state">{badge.label}</span>}
                                    </span>
                                )
                            })}
                        </div>
                    </div>
                    <div className="handoff-strip-right">
                        <span className="handoff-time">{duration || model.statusLabel || statusLabels[model.status]}</span>
                        {!live && !failed && !timedOut && <Check className="handoff-strip-done" size={13} aria-hidden="true" />}
                    </div>
                </div>
                {failed && model.notice && (
                    <div className="message-error-box handoff-error-inline" role="alert">
                        <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                        <span>{model.notice}</span>
                    </div>
                )}
            </div>

            {reports.map((report, index) => {
                const badge = reportBadge(report)
                const agentName = resolveAgentName(report.agentId, agentDirectory)
                const body = report.text ?? ''
                const preview = previewPlainText(body)
                const lineCount = body ? body.split(/\r?\n/).length : 0
                const openByDefault = badge.tone === 'fail' || (body.length <= 420 && lineCount <= 6)
                return (
                    <div className={`handoff-card is-incoming ${badge.tone === 'fail' ? 'is-fail' : ''}`} key={`${report.agentId}-${index}`}>
                        <details className="handoff-details" open={openByDefault || undefined}>
                            <summary className="handoff-summary">
                                <div className="handoff-route">
                                    <ChevronRight className="handoff-chev" size={13} strokeWidth={2} aria-hidden="true" />
                                    <span className={`handoff-pill is-${badge.tone}`}>
                                        <Inbox size={12} strokeWidth={1.9} aria-hidden="true" />
                                        <span>子代理汇报</span>
                                    </span>
                                    <span className="handoff-agent-name" title={report.agentId}>{agentName}</span>
                                    <span className={`handoff-tag is-${badge.tone}`}>{badge.label}</span>
                                </div>
                                <div className="handoff-actions">
                                    {onOpenSubagent && (
                                        <button
                                            className="handoff-jump"
                                            type="button"
                                            onClick={(event) => {
                                                event.preventDefault()
                                                event.stopPropagation()
                                                onOpenSubagent(report.agentId)
                                            }}
                                        >
                                            <span>查看子代理</span>
                                            <ExternalLink size={11} strokeWidth={1.9} aria-hidden="true" />
                                        </button>
                                    )}
                                </div>
                            </summary>

                            {preview && <div className="handoff-preview">{preview}</div>}

                            <div className="handoff-report-body">
                                {report.error && (
                                    <div className="message-error-box handoff-error-inline" role="alert">
                                        <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                                        <span>{formatRunFailure(report.error)}</span>
                                    </div>
                                )}
                                {body ? (
                                    <MessageMarkdown content={body} sessionId={sessionId} />
                                ) : (
                                    <p className="output-muted">本次汇报没有附带正文内容。</p>
                                )}
                                {body && (
                                    <div className="handoff-report-foot">
                                        <span className="handoff-report-id">{report.agentId}</span>
                                        <CopyIconButton
                                            className="message-copy-button"
                                            copiedLabel="汇报内容已复制"
                                            label="复制汇报内容"
                                            getText={() => body}
                                        />
                                    </div>
                                )}
                            </div>
                        </details>
                    </div>
                )
            })}
        </div>
    )
}

function CancelSubagentStrip({
    model,
    duration,
    agentDirectory,
    onOpenSubagent,
}: {
    model: CancelSubagentToolModel
    duration?: ReactNode
    agentDirectory?: AgentDirectory
    onOpenSubagent?: (id: string) => void
}) {
    const targetId = model.targetId
    const failed = Boolean(model.error)
    const name = targetId ? resolveAgentName(targetId, agentDirectory) : '子代理'

    return (
        <div className={`handoff-strip ${failed ? 'is-fail' : ''}`}>
            <div className="handoff-strip-main">
                <div className="handoff-strip-left">
                    <Ban className="handoff-strip-icon" size={13} aria-hidden="true" />
                    <span className="handoff-strip-label">取消子代理</span>
                    {targetId && (onOpenSubagent ? (
                        <button className="handoff-agent-pill" type="button" onClick={() => onOpenSubagent(targetId)}>
                            <span>{name}</span>
                        </button>
                    ) : (
                        <span className="handoff-agent-pill">{name}</span>
                    ))}
                </div>
                <div className="handoff-strip-right">
                    <span className="handoff-time">{duration || (failed ? '取消失败' : '已请求取消')}</span>
                </div>
            </div>
            {failed && model.notice && (
                <div className="message-error-box handoff-error-inline" role="alert">
                    <CircleAlert size={14} strokeWidth={1.8} aria-hidden="true" />
                    <span>{model.notice}</span>
                </div>
            )}
        </div>
    )
}

const startSubagentTool = defineStandaloneTool<StartSubagentToolModel>({
    names: ['start_subagent'],
    label: '委派子代理',
    parse: parseStartSubagent,
    renderCard: (model, ctx) => (
        <StartSubagentCard
            model={model}
            duration={ctx.duration}
            agentDirectory={ctx.agentDirectory}
            onOpenSubagent={ctx.onOpenSubagent}
        />
    ),
})

const waitSubagentTool = defineStandaloneTool<WaitSubagentToolModel>({
    names: ['wait_subagent'],
    label: '等待子代理',
    parse: parseWaitSubagent,
    renderCard: (model, ctx) => (
        <WaitSubagentCard
            model={model}
            duration={ctx.duration}
            agentDirectory={ctx.agentDirectory}
            sessionId={ctx.sessionId}
            onOpenSubagent={ctx.onOpenSubagent}
        />
    ),
})

const cancelSubagentTool = defineStandaloneTool<CancelSubagentToolModel>({
    names: ['cancel_subagent'],
    label: '取消子代理',
    parse: parseCancelSubagent,
    renderCard: (model, ctx) => (
        <CancelSubagentStrip
            model={model}
            duration={ctx.duration}
            agentDirectory={ctx.agentDirectory}
            onOpenSubagent={ctx.onOpenSubagent}
        />
    ),
})

const reportToMainTool = defineStandaloneTool<ReportToMainToolModel>({
    names: ['report_to_main'],
    label: '向主代理汇报',
    parse: parseReportToMain,
    renderCard: (model, ctx) => (
        <ReportToMainCard
            model={model}
            duration={ctx.duration}
            sessionId={ctx.sessionId}
        />
    ),
})

/** 4 类主子协作工具（独立卡片/同步条布局，统一接入工具注册表）。 */
export const subagentTools: readonly RegisteredTool[] = [
    startSubagentTool,
    waitSubagentTool,
    cancelSubagentTool,
    reportToMainTool,
]
