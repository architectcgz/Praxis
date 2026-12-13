import { Fragment, useContext, useState } from 'react'
import { FolderOpen } from 'lucide-react'
import { revealPath } from '../../../../api'
import { readableError } from '../../../../shared/errors'
import { DiffCode, isDiffContent, MessageMarkdown, ProjectIdContext } from '../MarkdownViews'
import {
    formatJsonValue,
    isJsonObject,
    normalizeDisplayPath,
    type JsonObject,
    type JsonValue,
} from './definition'

const INPUT_FIELD_LABELS: Record<string, string> = {
    path: '路径',
    workdir: '工作目录',
    startLine: '起始行号',
    endLine: '结束行号',
    offset: '起始偏移（字节）',
    limit: '读取上限（字节）',
    command: '命令',
    timeout: '超时',
    pattern: '匹配模式',
    glob: '文件通配符',
    fixedStrings: '纯文本匹配',
    ignoreCase: '忽略大小写',
    maxResults: '最大结果数',
    task: '委派任务',
    name: '子代理名称',
    definitionId: '角色定义',
    allowedTools: '授权工具',
    names: '工具列表',
    agentIds: '目标子代理',
    agentId: '子代理 ID',
    mode: '等待模式',
    text: '正文',
}

const RESULT_FIELD_LABELS: Record<string, string> = {
    agentId: '代理 ID',
    runId: '执行 ID',
    status: '状态',
    outcome: '结果',
    outputFile: '转存文件路径',
    spillPath: '转存文件路径',
    savedPath: '转存文件路径',
    fullOutputPath: '转存文件路径',
    size: '大小（字节）',
    startLine: '起始行号',
    endLine: '结束行号',
    nextLine: '下一行号',
    offset: '起始偏移（字节）',
    nextOffset: '下一偏移（字节）',
    loaded: '已加载工具',
    message: '说明',
    exitCode: '退出码',
}

/** 超长输出转存路径横幅，提供本地文件管理器一键定位能力。 */
export function SpillPathBanner({ sessionId, path }: { sessionId?: string; path: string }) {
    const projectId = useContext(ProjectIdContext)
    const [error, setError] = useState('')
    const [opening, setOpening] = useState(false)

    const reveal = async () => {
        if (!sessionId || opening) return
        setOpening(true)
        setError('')
        try {
            await revealPath(projectId, sessionId, path)
        } catch (reason) {
            setError(readableError(reason))
        } finally {
            setOpening(false)
        }
    }

    return (
        <div className="output-spill-banner">
            <div className="output-spill-copy">
                <span className="output-section-label">超长输出已转存至本地文件</span>
                <code className="output-spill-path">{path}</code>
                {error && <span className="output-spill-error" role="alert">{error}</span>}
            </div>
            {sessionId && (
                <button
                    type="button"
                    className="output-button"
                    disabled={opening}
                    onClick={() => void reveal()}
                >
                    <FolderOpen size={12} strokeWidth={1.8} aria-hidden="true" />
                    <span>{opening ? '正在定位…' : '定位文件'}</span>
                </button>
            )}
        </div>
    )
}

/** 通用工具结构化参数键值网格，供通用兜底工具或需要参数摘要的工具复用。 */
export function ToolInputFields({ fields }: { fields: JsonObject }) {
    const entries = Object.entries(fields).filter(([, value]) => value !== '' && value !== null)
    if (entries.length === 0) return <p className="output-muted">无参数</p>
    return (
        <dl className="output-kv-grid">
            {entries.map(([key, value]) => (
                <Fragment key={key}>
                    <dt>{INPUT_FIELD_LABELS[key] || key}</dt>
                    <dd>{renderInputValue(key, value)}</dd>
                </Fragment>
            ))}
        </dl>
    )
}

/** 通用工具回执正文渲染器：自动识别 Diff、结构化 JSON、Markdown 与纯文本，并支持附带转存横幅。 */
export function ToolResultContent({
    content,
    sessionId,
    spillPath,
}: {
    content: string | JsonObject
    sessionId?: string
    spillPath?: string
}) {
    const body = (() => {
        if (typeof content !== 'string') return <StructuredObject fields={content} />
        if (isDiffContent(content)) return <DiffCode content={content} />
        const structured = parseStructuredJSON(content)
        if (structured !== undefined) return <StructuredResult value={structured} />
        if (content.includes('```') || /(?:^|\n)\s{0,3}(?:#{1,6}\s|>\s|[-*+]\s|\d+\.\s)/.test(content)) {
            return <MessageMarkdown content={content} sessionId={sessionId} />
        }
        return <pre className="output-text">{content}</pre>
    })()

    return (
        <>
            {spillPath && <SpillPathBanner sessionId={sessionId} path={spillPath} />}
            {body}
        </>
    )
}

function renderInputValue(key: string, value: JsonValue) {
    if (Array.isArray(value)) {
        if (value.length === 0) return <span className="output-muted">空</span>
        if (value.every((item) => typeof item === 'string' || typeof item === 'number')) {
            return (
                <span className="output-kv-chips">
                    {value.map((item, index) => <code className="output-kv-chip" key={`${String(item)}-${index}`}>{String(item)}</code>)}
                </span>
            )
        }
        return <pre className="output-text">{formatJsonValue(value)}</pre>
    }
    if (isJsonObject(value)) {
        return <pre className="output-text">{formatJsonValue(value)}</pre>
    }
    if (typeof value === 'number') {
        if (key === 'timeout') return <span>{value} 秒</span>
        if (key === 'offset' || key === 'limit') return <span>{value} 字节</span>
        return <code>{String(value)}</code>
    }
    if (typeof value === 'boolean') return <code>{value ? '是' : '否'}</code>
    const text = String(value)
    if (key === 'mode') return <span>{text === 'all' ? '全部完成 (all)' : text === 'any' ? '任一汇报 (any)' : text}</span>
    if (key === 'task' || key === 'text') return <span className="output-kv-text">{text}</span>
    if (key === 'path' || key === 'workdir') return <code>{normalizeDisplayPath(text)}</code>
    return <code>{text}</code>
}

type StructuredJSON = JsonObject | JsonValue[]

function parseStructuredJSON(content: string): StructuredJSON | undefined {
    const trimmed = content.trim()
    if (!(trimmed.startsWith('{') && trimmed.endsWith('}')) && !(trimmed.startsWith('[') && trimmed.endsWith(']'))) {
        return undefined
    }
    try {
        const parsed = JSON.parse(trimmed) as JsonValue
        if (Array.isArray(parsed)) return parsed
        return isJsonObject(parsed) ? parsed : undefined
    } catch {
        return undefined
    }
}

function StructuredResult({ value }: { value: StructuredJSON }) {
    if (Array.isArray(value)) {
        if (value.length === 0) return <p className="output-muted">空列表</p>
        if (value.every((item) => typeof item !== 'object' || item === null)) {
            return (
                <span className="output-kv-chips">
                    {value.map((item, index) => <code className="output-kv-chip" key={index}>{String(item)}</code>)}
                </span>
            )
        }
        return (
            <div className="output-kv-items">
                {value.map((item, index) => (
                    <div className="output-kv-item" key={index}>
                        {isJsonObject(item)
                            ? <StructuredObject fields={item} />
                            : <code>{Array.isArray(item) ? formatJsonValue(item) : String(item)}</code>}
                    </div>
                ))}
            </div>
        )
    }
    return <StructuredObject fields={value} />
}

function StructuredObject({ fields }: { fields: JsonObject }) {
    const entries = Object.entries(fields).filter(([, value]) => value !== '' && value !== null)
    if (entries.length === 0) return <p className="output-muted">空对象</p>
    return (
        <dl className="output-kv-grid">
            {entries.map(([key, value]) => (
                <Fragment key={key}>
                    <dt>{RESULT_FIELD_LABELS[key] || key}</dt>
                    <dd>{renderResultValue(key, value)}</dd>
                </Fragment>
            ))}
        </dl>
    )
}

function renderResultValue(key: string, value: JsonValue) {
    if (Array.isArray(value)) {
        if (value.length === 0) return <span className="output-muted">空</span>
        if (value.every((item) => typeof item !== 'object' || item === null)) {
            return (
                <span className="output-kv-chips">
                    {value.map((item, index) => <code className="output-kv-chip" key={index}>{String(item)}</code>)}
                </span>
            )
        }
        return <pre className="output-text">{formatJsonValue(value)}</pre>
    }
    if (isJsonObject(value)) {
        return <pre className="output-text">{formatJsonValue(value)}</pre>
    }
    if ((key === 'size' || key === 'offset' || key === 'nextOffset') && typeof value === 'number') {
        return <span>{value} 字节</span>
    }
    if (typeof value === 'boolean') return <code>{value ? '是' : '否'}</code>
    if (key === 'message') return <span className="output-kv-text">{String(value)}</span>
    return <code>{String(value)}</code>
}
