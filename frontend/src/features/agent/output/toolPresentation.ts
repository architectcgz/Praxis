export type ToolStatus = 'queued' | 'awaiting_approval' | 'running' | 'completed' | 'failed' | 'timeout' | 'cancelled' | 'retrying' | 'blocked' | 'info' | 'unknown'

export type ToolPresentation = {
    name: string
    label: string
    summary: string
    input: Record<string, unknown>
    decodedInput: DecodedToolValue
    result: Record<string, unknown>
    content: string
    contentRecord?: Record<string, unknown>
    status: ToolStatus
    notice: string
    truncated: boolean
    exitCode?: number
    nextOffset?: number
}

const toolLabels: Record<string, string> = {
    bash: '终端',
    read_file: '读取',
    apply_patch: '补丁',
    subagent_start: '委派子代理',
    subagent_wait: '等待子代理',
    send_to_subagent: '补充指令',
    subagent_cancel: '取消子代理',
    report_to_parent: '向主代理汇报',
}

/** 将字节数格式化为紧凑可读文本。 */
export function formatByteSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes >= 10 * 1024 ? 0 : 1)} KB`
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

type DecodedToolValue = { value: unknown; rawText?: string }

function decodeToolValue(value: unknown): DecodedToolValue {
    if (typeof value !== 'string') return { value }
    try {
        return { value: JSON.parse(value) as unknown, rawText: value }
    } catch {
        return { value: undefined, rawText: value }
    }
}

function toolRecord(value: unknown): Record<string, unknown> | undefined {
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : undefined
}

/** 格式化已解码参数；解码失败时保留原文。 */
export function formatToolInput({ value, rawText }: DecodedToolValue): string {
    if (rawText !== undefined) {
        return value === undefined ? rawText : formatToolValue(value)
    }
    return formatToolValue(value ?? {})
}

export function formatToolValue(value: unknown): string {
    try {
        return JSON.stringify(value, null, 2) || '{}'
    } catch {
        return String(value)
    }
}

/** 为各类工具提取紧凑且可扫描的单行摘要。 */
function summarizeToolInput(name: string, input: Record<string, unknown>): string {
    const command = stringValue(input.command)
    if (command) return command
    const path = stringValue(input.path)
    if (path) {
        if (name === 'read_file') {
            const offset = typeof input.offset === 'number' && input.offset > 0 ? input.offset : undefined
            if (offset !== undefined) {
                return `${path} (@${formatByteSize(offset)})`
            }
        }
        return path
    }
    const pattern = stringValue(input.pattern)
    if (pattern) return pattern
    if (name === 'subagent_start') {
        const task = stringValue(input.task).replace(/\s+/g, ' ').trim()
        const tools = Array.isArray(input.allowedTools) ? input.allowedTools.filter((item) => typeof item === 'string') : []
        if (task) return tools.length > 0 ? `[${tools.join(', ')}] ${task}` : task
    }
    if (name === 'subagent_wait') {
        const ids = Array.isArray(input.ids) ? input.ids.length : 0
        const mode = stringValue(input.mode) === 'all' ? '全部' : '任一'
        return `等待 ${ids} 个子代理 · ${mode}`
    }
    if (name === 'send_to_subagent') {
        const message = stringValue(input.message).replace(/\s+/g, ' ').trim()
        if (message) return message
    }
    if (name === 'subagent_cancel') {
        const id = stringValue(input.id)
        if (id) return `取消 ${id}`
    }
    if (name === 'report_to_parent') {
        const message = stringValue(input.message).replace(/\s+/g, ' ').trim()
        if (message) return message
    }
    return name || '工具'
}

/** 按真实结果生成状态和必要提示；错误详情保留在正文，没有结果时使用调用方状态。 */
export function presentTool(name: string, inputValue: unknown, resultText?: string, isError = false, pendingStatus: ToolStatus = 'running'): ToolPresentation {
    const decodedInput = decodeToolValue(inputValue)
    const input = toolRecord(decodedInput.value) ?? {}
    const resultRecord = toolRecord(decodeToolValue(resultText).value)
    const result = resultRecord ?? {}
    const label = toolLabels[name] || name || '工具'
    let summary = summarizeToolInput(name, input)
    const text = typeof result.output === 'string' ? result.output
        : typeof result.content === 'string' ? result.content
        : typeof result.message === 'string' ? result.message
        : undefined
    const contentRecord = text === undefined ? resultRecord : undefined
    const content = text ?? (contentRecord && Object.keys(contentRecord).length > 0 ? JSON.stringify(contentRecord, null, 2) : resultText || '')
    const exitCode = typeof result.exitCode === 'number' ? result.exitCode : undefined
    const nextOffset = typeof result.nextOffset === 'number' ? result.nextOffset : undefined
    const truncated = result.truncated === true || nextOffset !== undefined
    let status: ToolStatus = resultText === undefined ? pendingStatus : isError || result.error ? 'failed' : 'completed'
    let notice = ''
    const errorText = `${stringValue(result.error)} ${content}`
    if (name === 'subagent_wait' && status === 'completed' && result.status === 'timed_out') {
        summary = `${summary} · 等待超时`
        notice = '尚未结束的子代理会继续运行。'
    } else if (result.timedOut === true || (status === 'failed' && /ETIMEDOUT|deadline exceeded|timed?\s*out|超时/i.test(errorText))) {
        status = 'timeout'
        notice = '执行超过等待上限，已返回的输出保留在下方。'
    } else if (status === 'failed' && /cancelled|canceled|context canceled|已取消/i.test(errorText)) {
        status = 'cancelled'
        notice = '执行已取消，已返回的输出保留在下方。'
    } else if (exitCode !== undefined && exitCode !== 0) {
        if (exitCode === 1 && !content.trim() && /^\s*(?:rg|grep)\b/.test(stringValue(input.command)) && !isError && !result.error) {
            status = 'info'
            notice = '搜索无结果 · 没有找到匹配项。'
        } else {
            status = 'failed'
            notice = '命令执行失败 · 详情见下方输出。'
        }
    } else if (status === 'completed' && !content.trim()) {
        notice = name === 'read_file' ? '文件为空 · 已读取的范围没有文本内容。' : ''
    }
    return { name, label, summary, input, decodedInput, result, content, contentRecord, status, notice, truncated, exitCode, nextOffset }
}

export type PatchFile = {
    path: string
    from?: string
    action: string
    diff: string
    added: number
    removed: number
}

/** 从 apply_patch 请求提取文件和差异；不把请求内容当作已成功写入的结果。 */
export function parsePatchFiles(patch: string): PatchFile[] {
    const files: PatchFile[] = []
    let current: PatchFile | undefined
    for (const line of patch.replace(/\r\n/g, '\n').split('\n')) {
        const header = line.match(/^\*\*\* (Add|Update|Delete) File: (.+)$/)
        if (header) {
            current = { path: header[2], action: { Add: 'added', Update: 'updated', Delete: 'deleted' }[header[1]] || 'updated', diff: '', added: 0, removed: 0 }
            files.push(current)
        } else if (current && line.startsWith('*** Move to: ')) {
            current.from = current.path
            current.path = line.slice('*** Move to: '.length)
            current.action = 'moved'
        } else if (current && !line.startsWith('*** ')) {
            current.diff += `${current.diff ? '\n' : ''}${line}`
            if (line.startsWith('+')) current.added++
            if (line.startsWith('-')) current.removed++
        }
    }
    return files
}

/** 合并补丁请求与已返回的文件清单，保留结果中的实际操作和路径。 */
export function patchFiles(input: Record<string, unknown>, result: Record<string, unknown>): PatchFile[] {
    const requested = parsePatchFiles(stringValue(input.patch))
    if (!Array.isArray(result.files)) return requested
    return result.files.flatMap((value) => {
        const file = toolRecord(decodeToolValue(value).value)
        if (typeof file?.path !== 'string') return []
        const request = requested.find((item) => item.path === file.path || item.path === file.from)
        return [{
            path: file.path,
            from: stringValue(file.from) || request?.from,
            action: stringValue(file.action) || request?.action || 'updated',
            diff: request?.diff || '',
            added: request?.added || 0,
            removed: request?.removed || 0,
        }]
    })
}

function stringValue(value: unknown): string {
    return typeof value === 'string' ? value : ''
}
