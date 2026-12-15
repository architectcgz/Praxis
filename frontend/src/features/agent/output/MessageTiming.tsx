import type { CompactionStats, Timing, Usage } from '../../../api'
import { DurationLabel } from '../../timing/DurationLabel'
import { formatDuration } from '../../timing/timing'
import { formatRequestUsage, formatUsageSummary } from '../modelUsage'

export function MessageTiming({
    record,
    startedAt,
    usage,
    compaction,
    running = false,
    durationOnly = false,
}: {
    record?: Timing | null
    startedAt?: string
    usage?: Usage | null
    compaction?: CompactionStats | null
    running?: boolean
    durationOnly?: boolean
}) {
    if (!record && !startedAt && !usage && !compaction) return null
    if (durationOnly && !record && !startedAt) return null
    const formatted = compaction
        ? formatUsageSummary(compaction.usage, compaction.modelRequests, '本次主动压缩用量')
        : usage
            ? formatRequestUsage(usage)
            : null
    const firstResponse = record?.firstResponseMs == null ? '' : `首响应：${formatDuration(record.firstResponseMs)}`
    const title = formatted
        ? [formatted.details, firstResponse].filter(Boolean).join('\n')
        : firstResponse

    if (durationOnly) {
        return (
            <span className="message-timing message-timing-elapsed">
                <DurationLabel
                    record={record}
                    startedAt={startedAt}
                    running={running}
                    label=""
                    compact
                    title={title || undefined}
                />
            </span>
        )
    }

    return (
        <span className="message-timing">
            <DurationLabel record={record} startedAt={startedAt} running={running} label="" compact />
            {formatted && formatted.labels.length > 0 && (
                <span className="operation-token-usage" title={title} aria-label={title}>
                    {formatted.labels.map((label) => <span key={label}>{label}</span>)}
                </span>
            )}
        </span>
    )
}
