import type {
    HistoryEntry,
    MessageHistoryEntry,
    ModelErrorHistoryEntry,
    RunSummaryHistoryEntry,
    SummaryHistoryEntry,
} from '../../../api'
import type { PairedToolResult } from '../types'

export type ConversationBlock =
    | {
        kind: 'message'
        offset: number
        entry: MessageHistoryEntry
        continuation: boolean
        hasContinuation: boolean
        copyContent: string
        pairedResults?: Record<string, PairedToolResult>
        runSummary?: RunSummaryHistoryEntry
    }
    | {
        kind: 'summary'
        offset: number
        entry: SummaryHistoryEntry
    }
    | {
        kind: 'error'
        offset: number
        entry: ModelErrorHistoryEntry
    }
    | {
        kind: 'run_summary'
        offset: number
        entry: RunSummaryHistoryEntry
    }

function extractMessageText(entry: MessageHistoryEntry): string {
    return entry.content
        .filter((block) => block.kind === 'text')
        .map((block) => block.text)
        .join('')
}

/**
 * 纯历史变换函数（严格按 contract-history-jsonl §3.6）：
 * 1. 按 offset 升序扫描，将每条 tool 消息中的 tool_result 与其前方最近一条未闭合 assistant 的同 callId 配对；
 * 2. 相邻且中间未被 user / summary / run_summary 隔开的 assistant 消息自动合并为连续回复组（隐藏后续头像并提供整组复制）。
 */
export function buildConversationBlocks(entries: readonly HistoryEntry[]): ConversationBlock[] {
    if (entries.length === 0) return []

    // 第一趟：记录未闭合的 assistant tool_call 索引并配对后续 tool_result。
    // 后端分页已做边界对齐且恢复流程保证工具交互闭合，每条 tool_result 均归属前方同 callId 的 assistant。
    const openCallToAssistantOffset = new Map<string, number>()
    const pairedByAssistantOffset = new Map<number, Record<string, PairedToolResult>>()

    for (const entry of entries) {
        if (entry.kind !== 'message') continue
        if (entry.role === 'assistant') {
            for (const block of entry.content) {
                if (block.kind === 'tool_call' && block.callId) {
                    openCallToAssistantOffset.set(block.callId, entry.offset)
                }
            }
            continue
        }
        if (entry.role === 'tool') {
            for (const block of entry.content) {
                if (block.kind !== 'tool_result' || !block.callId) continue
                const ownerOffset = openCallToAssistantOffset.get(block.callId)
                if (ownerOffset === undefined) continue
                openCallToAssistantOffset.delete(block.callId)
                const map = pairedByAssistantOffset.get(ownerOffset) ?? {}
                map[block.callId] = {
                    text: block.text ?? '',
                    error: block.error ?? undefined,
                    timing: block.timing ?? entry.timing ?? undefined,
                    loadedTools: block.loadedTools ?? undefined,
                }
                pairedByAssistantOffset.set(ownerOffset, map)
            }
        }
    }

    // 第二趟：构建可见块列表（tool 消息已并入对应 assistant 卡片）。
    const rawBlocks: ConversationBlock[] = []
    for (const entry of entries) {
        if (entry.kind === 'summary') {
            rawBlocks.push({ kind: 'summary', offset: entry.offset, entry })
            continue
        }
        if (entry.kind === 'error' || entry.kind === 'interrupted') {
            rawBlocks.push({ kind: 'error', offset: entry.offset, entry })
            continue
        }
        if (entry.kind === 'run_summary') {
            rawBlocks.push({ kind: 'run_summary', offset: entry.offset, entry })
            continue
        }
        if (entry.role === 'tool') {
            continue
        }
        rawBlocks.push({
            kind: 'message',
            offset: entry.offset,
            entry,
            continuation: false,
            hasContinuation: false,
            copyContent: extractMessageText(entry),
            pairedResults: entry.role === 'assistant' ? pairedByAssistantOffset.get(entry.offset) : undefined,
        })
    }

    // 第三趟：计算连续 assistant 分组（忽略中间的 error 重试块，但被 user / summary / run_summary 隔断）。
    const isAssistantBlock = (block?: ConversationBlock): block is Extract<ConversationBlock, { kind: 'message' }> => (
        Boolean(block && block.kind === 'message' && block.entry.role === 'assistant')
    )
    const breaksAssistantGroup = (block?: ConversationBlock): boolean => {
        if (!block) return true
        if (block.kind === 'summary' || block.kind === 'run_summary') return true
        if (block.kind === 'message' && block.entry.role !== 'assistant') return true
        return false
    }

    let currentGroupTexts: string[] = []
    const groupedBlocks: ConversationBlock[] = rawBlocks.map((block, index) => {
        if (!isAssistantBlock(block)) {
            if (breaksAssistantGroup(block)) {
                currentGroupTexts = []
            }
            return block
        }

        // 查找前方是否同属连续助手组
        let prevAssistantIndex = -1
        for (let i = index - 1; i >= 0; i -= 1) {
            if (breaksAssistantGroup(rawBlocks[i])) break
            if (isAssistantBlock(rawBlocks[i])) {
                prevAssistantIndex = i
                break
            }
        }
        // 查找后方是否仍有连续助手回复
        let nextAssistantIndex = -1
        for (let i = index + 1; i < rawBlocks.length; i += 1) {
            if (breaksAssistantGroup(rawBlocks[i])) break
            if (isAssistantBlock(rawBlocks[i])) {
                nextAssistantIndex = i
                break
            }
        }

        const continuation = prevAssistantIndex >= 0
        const hasContinuation = nextAssistantIndex >= 0
        if (!continuation) {
            currentGroupTexts = []
        }
        const ownText = extractMessageText(block.entry).trim()
        if (ownText) {
            currentGroupTexts.push(ownText)
        }
        const copyContent = hasContinuation ? '' : currentGroupTexts.join('\n\n')
        return {
            kind: 'message',
            offset: block.offset,
            entry: block.entry,
            continuation,
            hasContinuation,
            copyContent,
            pairedResults: block.pairedResults,
        }
    })

    // 第四趟：将紧跟在助手回复末尾的 run_summary 归属到该回复块内，避免作为孤立横幅打断阅读流。
    const mergedBlocks: ConversationBlock[] = []
    for (const block of groupedBlocks) {
        if (block.kind === 'run_summary') {
            const previous = mergedBlocks[mergedBlocks.length - 1]
            if (previous?.kind === 'message' && previous.entry.role === 'assistant' && !previous.runSummary) {
                mergedBlocks[mergedBlocks.length - 1] = {
                    ...previous,
                    runSummary: block.entry,
                }
                continue
            }
        }
        mergedBlocks.push(block)
    }
    return mergedBlocks
}
