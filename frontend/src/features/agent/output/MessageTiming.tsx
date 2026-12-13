import type { Timing, Usage } from '../../../api'
import { DurationLabel } from '../../timing/DurationLabel'
import { formatDuration } from '../../timing/timing'
import { formatRequestUsage } from '../modelUsage'

export function MessageTiming({
    record,
    usage,
    running = false,
    durationOnly = false,
}: {
    record?: Timing | null
    usage?: Usage | null
    running?: boolean
    durationOnly?: boolean
}) {
    if (!record && !usage) return null
    if (durationOnly && !record) return null
    const formatted = usage ? formatRequestUsage(usage) : null
    const firstResponse = record?.firstResponseMs == null ? '' : `首响应：${formatDuration(record.firstResponseMs)}`
    const title = formatted
        ? [formatted.details, firstResponse].filter(Boolean).join('\n')
        : firstResponse

    if (durationOnly) {
        return (
            <span className="message-timing message-timing-elapsed">
                <DurationLabel record={record} running={running} label="" compact title={title || undefined} />
            </span>
        )
    }

    return (
        <span className="message-timing">
            <DurationLabel record={record} running={running} label="" compact />
            {formatted && formatted.labels.length > 0 && (
                <span className="operation-token-usage" title={title} aria-label={title}>
                    {formatted.labels.map((label) => <span key={label}>{label}</span>)}
                </span>
            )}
        </span>
    )
}
