import {
    EMPTY_AGENT_TOTALS,
    EMPTY_USAGE_TOTALS,
    type AgentTotals,
    type RunStats,
    type Usage,
    type UsageTotals,
} from '../../api'

const compactCount = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 1 })
const exactCount = new Intl.NumberFormat('zh-CN')

export type FormattedUsage = {
    hasAnyReport: boolean
    totalLabel: string
    inputLabel: string
    outputLabel: string
    cacheRate: number | null
    cacheReadLabel: string | null
    cacheCreationLabel: string | null
    labels: string[]
    details: string
    isPartial: boolean
}

export function formatCompactCount(value: number): string {
    return compactCount.format(value)
}

function addUsageTotals(left: UsageTotals, right: UsageTotals): UsageTotals {
    return {
        inputTokens: left.inputTokens + right.inputTokens,
        outputTokens: left.outputTokens + right.outputTokens,
        cacheReadInputTokens: left.cacheReadInputTokens + right.cacheReadInputTokens,
        cacheCreationInputTokens: left.cacheCreationInputTokens + right.cacheCreationInputTokens,
        reportedRequests: left.reportedRequests + right.reportedRequests,
        inputReports: left.inputReports + right.inputReports,
        outputReports: left.outputReports + right.outputReports,
        cacheReadReports: left.cacheReadReports + right.cacheReadReports,
        cacheCreationReports: left.cacheCreationReports + right.cacheCreationReports,
    }
}

/** 将持久化累计前缀和 baseTotal 与运行中实时增量 activeRunProgress 无失真叠加。 */
export function combineAgentTotals(base: AgentTotals, progress: RunStats): AgentTotals {
    const hasProgress = progress.turns > 0
        || progress.modelRequests > 0
        || progress.toolCalls > 0
        || progress.usage.reportedRequests > 0
    if (!hasProgress) return base
    return {
        runs: base.runs,
        turns: base.turns + progress.turns,
        modelRequests: base.modelRequests + progress.modelRequests,
        toolCalls: base.toolCalls + progress.toolCalls,
        usage: addUsageTotals(base.usage, progress.usage),
    }
}

/** 汇总主代理与全部子代理的全量统计（缓存不重复计入总量，不受分页或未点开子代理影响）。 */
export function aggregateSessionTotals(agents: readonly AgentTotals[]): AgentTotals {
    if (agents.length === 0) return EMPTY_AGENT_TOTALS
    let runs = 0
    let turns = 0
    let modelRequests = 0
    let toolCalls = 0
    let usage = EMPTY_USAGE_TOTALS
    for (const item of agents) {
        runs += item.runs
        turns += item.turns
        modelRequests += item.modelRequests
        toolCalls += item.toolCalls
        usage = addUsageTotals(usage, item.usage)
    }
    return { runs, turns, modelRequests, toolCalls, usage }
}

function computeCacheRate(totals: UsageTotals): number | null {
    if (totals.inputReports <= 0 || totals.cacheReadReports <= 0 || totals.inputTokens <= 0) {
        return null
    }
    return Math.min(100, Math.round((totals.cacheReadInputTokens / totals.inputTokens) * 100))
}

/**
 * 严格依据 *Reports 区分“未知/未上报”与“已知零值”：
 * - *Reports === 0 表示从未上报（展示“未上报”/“--”，绝不伪装为 0）；
 * - *Reports > 0 且数值为 0 时如实展示 0；
 * - 0 < *Reports < expectedRequests 时在紧凑数字后附 + 并在悬停明细注明部分请求未上报。
 */
export function formatUsageSummary(
    totals: UsageTotals,
    expectedRequests: number,
    title?: string,
): FormattedUsage {
    const baseline = Math.max(expectedRequests, totals.reportedRequests)
    const hasInput = totals.inputReports > 0
    const hasOutput = totals.outputReports > 0
    const hasCacheRead = totals.cacheReadReports > 0
    const hasCacheCreation = totals.cacheCreationReports > 0
    const hasAnyReport = hasInput || hasOutput || hasCacheRead || hasCacheCreation

    const partialInput = hasInput && baseline > totals.inputReports
    const partialOutput = hasOutput && baseline > totals.outputReports
    const partialCacheRead = hasCacheRead && baseline > totals.cacheReadReports
    const partialCacheCreation = hasCacheCreation && baseline > totals.cacheCreationReports
    const totalPartial = partialInput || partialOutput || (hasInput !== hasOutput)
    const isPartial = partialInput || partialOutput || partialCacheRead || partialCacheCreation

    const totalTokens = totals.inputTokens + totals.outputTokens
    const cacheRate = computeCacheRate(totals)

    const fmtCompact = (reported: boolean, value: number, partial: boolean) => (
        reported ? `${compactCount.format(value)}${partial ? '+' : ''}` : '未上报'
    )
    const fmtExact = (reported: boolean, value: number, partial: boolean, extra = '') => {
        if (!reported) return '未上报'
        return `${exactCount.format(value)} tokens${partial ? '（部分请求未上报，仅为下限）' : ''}${extra}`
    }

    const totalLabel = hasInput || hasOutput
        ? `${compactCount.format(totalTokens)}${totalPartial ? '+' : ''}`
        : '未上报'
    const inputLabel = fmtCompact(hasInput, totals.inputTokens, partialInput)
    const outputLabel = fmtCompact(hasOutput, totals.outputTokens, partialOutput)
    const cacheReadLabel = hasCacheRead ? fmtCompact(true, totals.cacheReadInputTokens, partialCacheRead) : null
    const cacheCreationLabel = hasCacheCreation ? fmtCompact(true, totals.cacheCreationInputTokens, partialCacheCreation) : null

    const labels: string[] = []
    if (hasInput || hasOutput) {
        labels.push(`总计 ${totalLabel}`)
        labels.push(`输入 ${inputLabel}`)
        labels.push(`输出 ${outputLabel}`)
    } else if (expectedRequests > 0) {
        labels.push('用量未上报')
    }
    if (cacheRate !== null) labels.push(`缓存 ${cacheRate}%`)
    if (cacheReadLabel !== null) labels.push(`缓存读 ${cacheReadLabel}`)
    if (cacheCreationLabel !== null) labels.push(`缓存写 ${cacheCreationLabel}`)

    const detailLines: string[] = []
    if (title) detailLines.push(title)
    if (baseline > 0) {
        detailLines.push(`已上报请求：${totals.reportedRequests} / ${baseline}`)
    }
    detailLines.push(`总计：${hasInput || hasOutput ? fmtExact(true, totalTokens, totalPartial) : '未上报'}`)
    detailLines.push(`输入：${fmtExact(hasInput, totals.inputTokens, partialInput, hasInput ? '（含缓存）' : '')}`)
    detailLines.push(`输出：${fmtExact(hasOutput, totals.outputTokens, partialOutput)}`)
    if (cacheRate !== null) detailLines.push(`缓存命中率：${cacheRate}%`)
    detailLines.push(`缓存读取：${fmtExact(hasCacheRead, totals.cacheReadInputTokens, partialCacheRead)}`)
    detailLines.push(`缓存写入：${fmtExact(hasCacheCreation, totals.cacheCreationInputTokens, partialCacheCreation)}`)

    return {
        hasAnyReport,
        totalLabel,
        inputLabel,
        outputLabel,
        cacheRate,
        cacheReadLabel,
        cacheCreationLabel,
        labels,
        details: detailLines.join('\n'),
        isPartial,
    }
}

/** 格式化单次模型请求的 Usage，保留 undefined/null（未上报）与 0（已知零值）的语义区别。 */
export function formatRequestUsage(usage: Usage): FormattedUsage {
    const hasInput = usage.inputTokens !== undefined && usage.inputTokens !== null
    const hasOutput = usage.outputTokens !== undefined && usage.outputTokens !== null
    const hasCacheRead = usage.cacheReadInputTokens !== undefined && usage.cacheReadInputTokens !== null
    const hasCacheCreation = usage.cacheCreationInputTokens !== undefined && usage.cacheCreationInputTokens !== null
    const totals: UsageTotals = {
        inputTokens: hasInput ? usage.inputTokens! : 0,
        outputTokens: hasOutput ? usage.outputTokens! : 0,
        cacheReadInputTokens: hasCacheRead ? usage.cacheReadInputTokens! : 0,
        cacheCreationInputTokens: hasCacheCreation ? usage.cacheCreationInputTokens! : 0,
        reportedRequests: hasInput || hasOutput || hasCacheRead || hasCacheCreation ? 1 : 0,
        inputReports: hasInput ? 1 : 0,
        outputReports: hasOutput ? 1 : 0,
        cacheReadReports: hasCacheRead ? 1 : 0,
        cacheCreationReports: hasCacheCreation ? 1 : 0,
    }
    return formatUsageSummary(totals, 1, '本次模型请求')
}
