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
    offset: number
    limit?: number
    size?: number
    nextOffset?: number
    content: string
    spillPath?: string
    truncated: boolean
}

function parseReadFileTool(base: ToolBaseState): ReadFileToolModel {
    const label = '读取'
    const result = base.resultObj ?? {}
    const path = normalizeDisplayPath(readString(base.inputObj, 'path'))
    const offset = readNumber(base.inputObj, 'offset') ?? 0
    const limit = readNumber(base.inputObj, 'limit')
    const nextOffset = readNumber(result, 'nextOffset')
    const content = extractPrimaryText(result) ?? base.resultText
    const reportedSize = readNumber(result, 'size')
    const size = reportedSize ?? (content ? utf8Encoder.encode(content).length : undefined)
    const truncated = result.truncated === true || nextOffset !== undefined || Boolean(base.spillPath)

    const rangeParts = [
        offset > 0 ? `偏移 ${formatByteSize(offset)}` : '',
        limit !== undefined && limit > 0 ? `上限 ${formatByteSize(limit)}` : '',
    ].filter(Boolean)
    const summary = path
        ? (rangeParts.length > 0 ? `${path} (${rangeParts.join('，')})` : path)
        : label

    let notice = base.notice
    if (!base.error && base.hasResult && !content.trim()) {
        notice = '所读取的字节范围内暂无文本内容。'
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
        offset,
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

    const lines = model.content ? model.content.replace(/\r\n/g, '\n').split('\n') : []
    // 仅当 offset === 0（从文件开头读取）时行号精确，避免按字节偏移切片后伪造行号。
    const showLineNumbers = model.offset === 0 && lines.length > 0 && !model.error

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
                            <span className="output-code-ln" aria-hidden="true">{index + 1}</span>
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

/** read_file 工具：明确标注 UTF-8 字节范围单位（offset / limit / size / nextOffset），绝不误标为行号。 */
export const readFileTool = defineLedgerTool<ReadFileToolModel>({
    names: ['read_file'],
    label: '读取',
    icon: FileText,
    parse: parseReadFileTool,
    renderMetrics: (model) => {
        if (model.size === undefined && !model.truncated) return null
        return (
            <>
                {model.size !== undefined && <span className="act-metric-pill">{formatByteSize(model.size)}</span>}
                {model.truncated && <span className="act-metric-pill">已截断</span>}
            </>
        )
    },
    renderBody: (model, ctx) => <ReadFileToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => {
        if (model.size === undefined && model.offset <= 0 && model.limit === undefined && model.nextOffset === undefined && !model.notice) {
            return null
        }
        return (
            <>
                {model.size !== undefined && <span>读取 {formatByteSize(model.size)}（UTF-8 字节）</span>}
                {model.offset > 0 && <span>起始偏移 {model.offset} 字节</span>}
                {model.limit !== undefined && <span>上限 {model.limit} 字节</span>}
                {model.nextOffset !== undefined && <span>已截断 · 下一偏移 {model.nextOffset} 字节</span>}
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
            if (model.offset > 0 || model.limit !== undefined) {
                const rangeText = [
                    model.offset > 0 ? `起始偏移 ${formatByteSize(model.offset)}（${model.offset} 字节）` : '',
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
