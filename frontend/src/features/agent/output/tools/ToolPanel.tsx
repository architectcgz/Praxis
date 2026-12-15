import type { ReactNode } from 'react'
import {
    Check,
    ChevronRight,
    CircleAlert,
    Clock,
    LoaderCircle,
    ShieldAlert,
    type LucideIcon,
} from 'lucide-react'
import type { Failure, Timing } from '../../../../api'
import { DurationLabel } from '../../../timing/DurationLabel'
import { useToolApproval } from '../../ToolApprovals'
import type { AgentDirectory } from '../../types'
import { statusLabels } from '../OutputStatus'
import type { ToolStatus } from './definition'
import { getToolLayout, resolveToolCall } from './registry'

export type ToolPanelTone = 'done' | 'live' | 'wait' | 'bad' | 'idle'

/** 工具状态映射到五档视觉语义：已沉淀 / 正在发生 / 需要你 / 失败 / 等待。 */
function toolPanelTone(status: ToolStatus): ToolPanelTone {
    if (status === 'completed') return 'done'
    if (status === 'running' || status === 'retrying') return 'live'
    if (status === 'awaiting_approval') return 'wait'
    if (status === 'failed' || status === 'timeout') return 'bad'
    return 'idle'
}

const TONE_ICONS: Record<ToolPanelTone, LucideIcon> = {
    done: Check,
    live: LoaderCircle,
    wait: ShieldAlert,
    bad: CircleAlert,
    idle: Clock,
}

export type ToolPanelProps = {
    icon: LucideIcon
    name: string
    rawName?: string
    argument: string
    metrics?: ReactNode
    status: ToolStatus
    statusLabel?: string
    duration?: ReactNode
    open?: boolean
    foot?: ReactNode
    children: ReactNode
}

/**
 * 通用工具面板外壳：
 * - 折叠态统一呈现单行摘要（折叠箭头 + 图标动词 + 主参数 + 右侧微指标 + 耗时/状态词 + 语义标记）；
 * - 展开态统一承载扁平仪器域主体与可选底部脚注，具体工具只需实现解析与内容视图。
 */
export function ToolPanel({
    icon: ToolIcon,
    name,
    rawName,
    argument,
    metrics,
    status,
    statusLabel,
    duration,
    open = false,
    foot,
    children,
}: ToolPanelProps) {
    const tone = toolPanelTone(status)
    const StatusIcon = TONE_ICONS[tone]
    const label = statusLabel || statusLabels[status]
    const exceptional = tone === 'wait' || tone === 'bad'
    const meta = exceptional || !duration ? label : duration

    return (
        <details className="act" data-tone={tone} open={open || undefined}>
            <summary className="act-row">
                <ChevronRight className="act-chevron" size={13} strokeWidth={2} aria-hidden="true" />
                <span className="act-verb" title={rawName || name}>
                    <ToolIcon size={13} strokeWidth={1.85} aria-hidden="true" />
                    <span>{name}</span>
                </span>
                <span className="act-arg" title={argument}>{argument}</span>
                {metrics && <span className="act-metrics">{metrics}</span>}
                <span className="act-time">{meta}</span>
                <span className="act-mark" role="img" aria-label={label} title={label}>
                    <StatusIcon size={13} aria-hidden="true" />
                </span>
            </summary>
            <div className="act-body instrument">
                {children}
                {foot && <div className="instrument-foot">{foot}</div>}
            </div>
        </details>
    )
}

export type ToolPanelItem = {
    key: string
    callId?: string
    name: string
    input?: string
    resultText?: string
    resultError?: Failure
    timing?: Timing
    startedAt?: string
    pendingStatus?: ToolStatus
}

type ToolPanelGroupProps = {
    items: readonly ToolPanelItem[]
    runId?: string
    sessionId?: string
    agentDirectory?: AgentDirectory
    onOpenSubagent?: (id: string) => void
}

type GroupedToolSegment =
    | { kind: 'standalone'; item: ToolPanelItem }
    | { kind: 'ledger'; key: string; items: ToolPanelItem[] }

/**
 * 通用工具组容器：
 * 依据注册表声明的布局类型，自动将连续普通工具排列进 `.acts` 间隔列表，将独立卡片工具放入 `.handoff-slot`。
 */
export function ToolPanelGroup({
    items,
    runId,
    sessionId,
    agentDirectory,
    onOpenSubagent,
}: ToolPanelGroupProps) {
    const segments: GroupedToolSegment[] = []
    for (const item of items) {
        if (getToolLayout(item.name) === 'standalone') {
            segments.push({ kind: 'standalone', item })
            continue
        }
        const last = segments.at(-1)
        if (last?.kind === 'ledger') {
            last.items.push(item)
        } else {
            segments.push({ kind: 'ledger', key: item.key, items: [item] })
        }
    }

    return (
        <>
            {segments.map((segment) => (
                segment.kind === 'standalone' ? (
                    <div className="handoff-slot" key={segment.item.key}>
                        <ToolPanelEntry
                            item={segment.item}
                            runId={runId}
                            sessionId={sessionId}
                            agentDirectory={agentDirectory}
                            onOpenSubagent={onOpenSubagent}
                        />
                    </div>
                ) : (
                    <div className="acts" key={`ledger-${segment.key}`}>
                        {segment.items.map((item) => (
                            <ToolPanelEntry
                                key={item.key}
                                item={item}
                                runId={runId}
                                sessionId={sessionId}
                                agentDirectory={agentDirectory}
                                onOpenSubagent={onOpenSubagent}
                            />
                        ))}
                    </div>
                )
            ))}
        </>
    )
}

function ToolPanelEntry({
    item,
    runId,
    sessionId,
    agentDirectory,
    onOpenSubagent,
}: {
    item: ToolPanelItem
    runId?: string
    sessionId?: string
    agentDirectory?: AgentDirectory
    onOpenSubagent?: (id: string) => void
}) {
    const pendingStatus = item.pendingStatus ?? 'running'
    const hasResult = item.resultText !== undefined || item.resultError !== undefined
    const approval = useToolApproval(runId || '', item.callId)
    const pendingApproval = !hasResult ? approval?.pendingApproval : undefined
    const duration = item.timing || item.startedAt
        ? (
            <DurationLabel
                record={item.timing}
                startedAt={item.startedAt}
                running={!hasResult && !pendingApproval && pendingStatus === 'running'}
                label=""
            />
        )
        : undefined
    // 审批期间展示后端冻结原文参数，避免与原始模型参数不一致。
    const toolInput = pendingApproval ? pendingApproval.input : item.input
    const resolved = resolveToolCall(
        { name: item.name, input: toolInput },
        hasResult ? { text: item.resultText ?? '', error: item.resultError } : undefined,
        pendingApproval ? 'awaiting_approval' : pendingStatus,
    )

    if (resolved.layout === 'standalone') {
        return resolved.renderCard({
            duration,
            sessionId,
            agentDirectory,
            onOpenSubagent,
        })
    }

    return (
        <ToolPanel
            icon={resolved.icon}
            name={resolved.label}
            rawName={resolved.name}
            argument={resolved.summary}
            metrics={resolved.renderMetrics()}
            status={resolved.status}
            statusLabel={resolved.statusLabel}
            duration={duration}
            open={resolved.openByDefault}
            foot={resolved.renderFooter()}
        >
            {resolved.renderBody({
                sessionId,
                agentDirectory,
                onOpenSubagent,
            })}
        </ToolPanel>
    )
}
