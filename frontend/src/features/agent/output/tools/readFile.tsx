import { FileText } from 'lucide-react'
import { CopyIconButton } from '../CopyIconButton'
import { DiffCode, isDiffContent } from '../MarkdownViews'
import {
    defineLedgerTool,
    extractPrimaryText,
    formatByteSize,
    normalizeDisplayPath,
    readNumber,
    readString,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'
import { SpillPathBanner } from './shared'

const utf8Encoder = new TextEncoder()

type ReadFileToolModel = ToolPanelModel & {
    path: string
    hasPath: boolean
    startLine?: number
    endLine?: number
    resultStartLine?: number
    nextLine?: number
    offset: number
    hasExplicitOffset: boolean
    limit?: number
    size?: number
    nextOffset?: number
    content: string
    spillPath?: string
    truncated: boolean
}

function formatLineRange(startLine?: number, endLine?: number): string {
    if (startLine !== undefined && endLine !== undefined) {
        return startLine === endLine ? `第 ${startLine} 行` : `第 ${startLine}–${endLine} 行`
    }
    if (startLine !== undefined) {
        return `自第 ${startLine} 行`
    }
    return ''
}

function parseReadFileTool(base: ToolBaseState): ReadFileToolModel {
    const label = '读取'
    const result = base.resultObj ?? {}
    const path = normalizeDisplayPath(readString(base.inputObj, 'path'))
    const inputStartLine = readNumber(base.inputObj, 'startLine')
    const inputEndLine = readNumber(base.inputObj, 'endLine')
    const resultStartLine = readNumber(result, 'startLine')
    const resultEndLine = readNumber(result, 'endLine')
    const nextLine = readNumber(result, 'nextLine')
    const inputOffset = readNumber(base.inputObj, 'offset')
    const resultOffset = readNumber(result, 'offset')
    const offset = resultOffset ?? inputOffset ?? 0
    const hasExplicitOffset = inputOffset !== undefined
    const limit = readNumber(base.inputObj, 'limit')
    const nextOffset = readNumber(result, 'nextOffset')
    const content = extractPrimaryText(result) ?? base.resultText
    const reportedSize = readNumber(result, 'size')
    const size = reportedSize ?? (content ? utf8Encoder.encode(content).length : undefined)
    const truncated =
        result.truncated === true
        || nextLine !== undefined
        || nextOffset !== undefined
        || Boolean(base.spillPath)

    const startLine = resultStartLine ?? inputStartLine ?? (inputEndLine !== undefined ? 1 : undefined)
    const endLine = resultEndLine ?? inputEndLine
    const lineRangeText = !hasExplicitOffset ? formatLineRange(startLine, endLine) : ''
    const byteRangeParts = [
        offset > 0 ? `偏移 ${formatByteSize(offset)}` : '',
        limit !== undefined && limit > 0 ? `上限 ${formatByteSize(limit)}` : '',
    ].filter(Boolean)
    const summaryRange = lineRangeText || byteRangeParts.join('，')
    const summary = path
        ? (summaryRange ? `${path} (${summaryRange})` : path)
        : label

    let notice = base.notice
    if (!base.error && base.hasResult && !content.trim()) {
        notice = lineRangeText ? '所读取的行范围内暂无文本内容。' : '所读取的字节范围内暂无文本内容。'
    }

    return {
        name: base.name || 'read_file',
        label,
        summary,
        status: base.status,
        statusLabel: base.statusLabel,
        notice,
        error: base.error,
        hasResult: base.hasResult,
        path: path || '文件内容',
        hasPath: Boolean(path),
        startLine,
        endLine,
        resultStartLine,
        nextLine,
        offset,
        hasExplicitOffset,
        limit,
        size,
        nextOffset,
        content,
        spillPath: base.spillPath,
        truncated,
    }
}

function ReadFileToolBody({ model, sessionId }: { model: ReadFileToolModel; sessionId?: string }) {
    const awaitingApproval = model.status === 'awaiting_approval'
    if (awaitingApproval) return null

    // 按行读取时以后端返回的精确 startLine 起算；字节模式仅当 offset === 0 时起算第 1 行，避免伪造行号。
    const firstLineNumber = model.resultStartLine ?? (model.offset === 0 ? 1 : undefined)
    const normalizedContent = model.content.replace(/\r\n/g, '\n')
    const lineContent = normalizedContent.endsWith('\n') ? normalizedContent.slice(0, -1) : normalizedContent
    const lines = model.content ? lineContent.split('\n') : []
    const showLineNumbers = firstLineNumber !== undefined && lines.length > 0 && !model.error

    return (
        <section className={`output-section ${showLineNumbers ? 'output-file-numbered' : ''}`}>
            {model.spillPath && <SpillPathBanner sessionId={sessionId} path={model.spillPath} />}
            {model.content && (
                <div className="output-section-head output-file-head">
                    <span className="output-section-label">{model.path}</span>
                    <CopyIconButton
                        className="instrument-copy-button"
                        copiedLabel="文件内容已复制"
                        label="复制文件内容"
                        getText={() => model.content}
                    />
                </div>
            )}
            {!model.hasResult ? (
                <p className="output-muted">{model.status === 'running' ? '正在读取文件…' : '暂无输出'}</p>
            ) : !model.content ? (
                <p className="output-muted">{model.notice || '暂无输出'}</p>
            ) : showLineNumbers ? (
                <div className="output-code-lines" tabIndex={0} aria-label="文件内容">
                    {lines.map((line, index) => (
                        <div className="output-code-row" key={index}>
                            <span className="output-code-ln" aria-hidden="true">{firstLineNumber + index}</span>
                            <code>{line || ' '}</code>
                        </div>
                    ))}
                </div>
            ) : isDiffContent(model.content) ? (
                <DiffCode content={model.content} />
            ) : (
                <pre className="output-text output-file-content">{model.content}</pre>
            )}
        </section>
    )
}

/** read_file 工具：支持按行号区间（startLine / endLine / nextLine）与 UTF-8 字节范围（offset / limit / size / nextOffset）准确展示。 */
export const readFileTool = defineLedgerTool<ReadFileToolModel>({
    names: ['read_file'],
    label: '读取',
    icon: FileText,
    parse: parseReadFileTool,
    renderMetrics: (model) => {
        const lineText = !model.hasExplicitOffset ? formatLineRange(model.startLine, model.endLine) : ''
        if (!lineText && model.size === undefined && !model.truncated) return null
        return (
            <>
                {lineText && <span className="act-metric-pill">{lineText}</span>}
                {model.size !== undefined && <span className="act-metric-pill">{formatByteSize(model.size)}</span>}
                {model.truncated && <span className="act-metric-pill">已截断</span>}
            </>
        )
    },
    renderBody: (model, ctx) => <ReadFileToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => {
        const lineText = !model.hasExplicitOffset ? formatLineRange(model.startLine, model.endLine) : ''
        if (
            !lineText
            && model.size === undefined
            && model.offset <= 0
            && model.limit === undefined
            && model.nextLine === undefined
            && model.nextOffset === undefined
            && !model.notice
        ) {
            return null
        }
        return (
            <>
                {lineText && <span>{lineText}</span>}
                {model.size !== undefined && <span>文件大小 {formatByteSize(model.size)}（UTF-8 字节）</span>}
                {model.hasExplicitOffset && model.offset > 0 && <span>起始偏移 {model.offset} 字节</span>}
                {model.limit !== undefined && <span>上限 {model.limit} 字节</span>}
                {model.nextLine !== undefined ? (
                    <span>已截断 · 下一行第 {model.nextLine} 行</span>
                ) : (
                    model.nextOffset !== undefined && <span>已截断 · 下一偏移 {model.nextOffset} 字节</span>
                )}
                {model.notice && <span>{model.notice}</span>}
            </>
        )
    },
    approval: {
        getDetails: (model) => {
            const details = []
            if (model.hasPath) {
                details.push({ label: '目标路径', value: <code>{model.path}</code> })
            }
            const lineText = !model.hasExplicitOffset ? formatLineRange(model.startLine, model.endLine) : ''
            if (lineText) {
                details.push({ label: '行号范围', value: lineText })
            }
            if ((model.hasExplicitOffset && model.offset > 0) || model.limit !== undefined) {
                const rangeText = [
                    model.hasExplicitOffset && model.offset > 0
                        ? `起始偏移 ${formatByteSize(model.offset)}（${model.offset} 字节）`
                        : '',
                    model.limit !== undefined ? `读取上限 ${formatByteSize(model.limit)}（${model.limit} 字节）` : '',
                ].filter(Boolean).join(' · ')
                if (rangeText) {
                    details.push({ label: 'UTF-8 字节范围', value: rangeText })
                }
            }
            return details
        },
    },
})
