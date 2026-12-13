import { ChevronDown, FileDiff } from 'lucide-react'
import {
    buildGenericOutput,
    defineLedgerTool,
    formatRawJsonText,
    isJsonObject,
    normalizeDisplayPath,
    readString,
    type GenericToolOutput,
    type JsonObject,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'
import { ToolResultContent } from './shared'

type PatchFile = {
    path: string
    from?: string
    action: string
    diff: string
    added: number
    removed: number
}

type ApplyPatchToolModel = ToolPanelModel & {
    basePath: string
    patchText: string
    rawInput: string
    files: PatchFile[]
    totalAdded: number
    totalRemoved: number
    applied: boolean
    resultMessage?: string
    fallbackOutput: GenericToolOutput
    spillPath?: string
}

const ACTION_LABELS: Record<string, string> = {
    added: '新增',
    updated: '修改',
    deleted: '删除',
    moved: '移动',
}

/** 从 apply_patch 请求提取文件和差异，并统一规范化 Windows/POSIX 路径分隔符。 */
function parsePatchFiles(patch: string): PatchFile[] {
    const files: PatchFile[] = []
    let current: PatchFile | undefined
    for (const line of patch.replace(/\r\n/g, '\n').split('\n')) {
        const header = line.match(/^\*\*\* (Add|Update|Delete) File: (.+)$/)
        if (header) {
            current = {
                path: normalizeDisplayPath(header[2]),
                action: { Add: 'added', Update: 'updated', Delete: 'deleted' }[header[1]] || 'updated',
                diff: '',
                added: 0,
                removed: 0,
            }
            files.push(current)
        } else if (current && line.startsWith('*** Move to: ')) {
            current.from = current.path
            current.path = normalizeDisplayPath(line.slice('*** Move to: '.length))
            current.action = 'moved'
        } else if (current && !line.startsWith('*** ')) {
            current.diff += `${current.diff ? '\n' : ''}${line}`
            if (line.startsWith('+')) current.added += 1
            if (line.startsWith('-')) current.removed += 1
        }
    }
    return files
}

/** 合并补丁请求与返回的文件清单，规范化跨平台路径并保留实际变更操作。 */
function mergePatchFiles(patchText: string, result: JsonObject): { files: PatchFile[]; applied: boolean } {
    const requested = parsePatchFiles(patchText)
    if (!Array.isArray(result.files)) {
        return { files: requested, applied: false }
    }
    const merged = result.files.flatMap((entry): PatchFile[] => {
        if (!isJsonObject(entry)) return []
        const rawPath = readString(entry, 'path')
        if (!rawPath) return []
        const normalizedPath = normalizeDisplayPath(rawPath)
        const rawFrom = readString(entry, 'from')
        const normalizedFrom = rawFrom ? normalizeDisplayPath(rawFrom) : undefined
        const request = requested.find((item) => item.path === normalizedPath || (normalizedFrom && item.path === normalizedFrom))
        return [{
            path: normalizedPath,
            from: normalizedFrom || request?.from,
            action: readString(entry, 'action') || request?.action || 'updated',
            diff: request?.diff || '',
            added: request?.added || 0,
            removed: request?.removed || 0,
        }]
    })
    return { files: merged, applied: true }
}

function parseApplyPatchTool(base: ToolBaseState): ApplyPatchToolModel {
    const label = '补丁'
    const result = base.resultObj ?? {}
    const rawBasePath = readString(base.inputObj, 'path')
    const basePath = rawBasePath && rawBasePath !== '.' ? normalizeDisplayPath(rawBasePath) : ''
    const patchText = readString(base.inputObj, 'patch')
    const { files, applied } = mergePatchFiles(patchText, result)
    let totalAdded = 0
    let totalRemoved = 0
    for (const file of files) {
        totalAdded += file.added
        totalRemoved += file.removed
    }

    const summary = files.length === 1
        ? (files[0].from ? `${files[0].from} -> ${files[0].path}` : files[0].path)
        : files.length > 1
            ? `${files[0].path} 等 ${files.length} 个文件`
            : label

    const resultMessage = typeof result.message === 'string' ? result.message : undefined
    const fallbackOutput = buildGenericOutput(base.resultObj, base.resultText)

    return {
        name: base.name || 'apply_patch',
        label,
        summary,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        basePath,
        patchText,
        rawInput: base.rawInput,
        files,
        totalAdded,
        totalRemoved,
        applied,
        resultMessage,
        fallbackOutput,
        spillPath: base.spillPath,
    }
}

function PatchDiff({ content, addedFile }: { content: string; addedFile: boolean }) {
    let oldLine: number | undefined
    let newLine: number | undefined = addedFile ? 1 : undefined
    return (
        <div className="output-diff instrument-line-group" tabIndex={0} aria-label="代码差异，支持横向滚动">
            {content.split('\n').map((line, index) => {
                if (line.startsWith('@@')) {
                    const match = line.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)/)
                    oldLine = match ? Number(match[1]) : undefined
                    newLine = match ? Number(match[2]) : undefined
                    return (
                        <div className="output-diff-hunk instrument-line" data-kind="hunk" key={index}>
                            {line}
                        </div>
                    )
                }
                const kind = line.startsWith('+') ? 'add' : line.startsWith('-') ? 'del' : 'context'
                const before = kind === 'add' ? '' : oldLine
                const after = kind === 'del' ? '' : newLine
                if (kind !== 'add' && oldLine !== undefined) oldLine += 1
                if (kind !== 'del' && newLine !== undefined) newLine += 1
                return (
                    <div className="output-diff-row instrument-line" data-kind={kind} key={index}>
                        <span className="output-diff-number" aria-hidden="true">{before}</span>
                        <span className="output-diff-number" aria-hidden="true">{after}</span>
                        <span className="output-diff-sign" aria-hidden="true">{kind === 'context' ? ' ' : line[0]}</span>
                        <code>{line.slice(1) || ' '}</code>
                    </div>
                )
            })}
        </div>
    )
}

function PatchFileHeader({ file }: { file: PatchFile }) {
    return (
        <>
            <span className="output-file-action" data-action={file.action}>
                {ACTION_LABELS[file.action] || file.action}
            </span>
            <code className="output-file-path">
                {file.from ? `${file.from} -> ${file.path}` : file.path}
            </code>
            {(file.added > 0 || file.removed > 0) && (
                <span className="output-file-diffstat">
                    {file.added > 0 && <span className="is-add">+{file.added}</span>}
                    {file.removed > 0 && <span className="is-del">-{file.removed}</span>}
                </span>
            )}
        </>
    )
}

function ApplyPatchToolBody({ model, sessionId }: { model: ApplyPatchToolModel; sessionId?: string }) {
    const files = model.files
    const singleFile = files.length === 1 ? files[0] : null
    const awaitingApproval = model.status === 'awaiting_approval'
    const hasFallbackOutput = model.fallbackOutput.kind !== 'empty'
    const showOutputSection = !awaitingApproval && (
        Boolean(model.error)
        || Boolean(model.resultMessage)
        || (!model.applied && hasFallbackOutput)
    )

    return (
        <>
            {singleFile ? (
                <section className="output-section output-patch-single">
                    <div className="output-patch-file-bar">
                        <PatchFileHeader file={singleFile} />
                    </div>
                    {singleFile.diff ? (
                        <PatchDiff content={singleFile.diff} addedFile={singleFile.action === 'added'} />
                    ) : (
                        <p className="output-muted output-patch-empty">请求未提供差异内容</p>
                    )}
                </section>
            ) : (
                <section className="output-section output-input">
                    {files.length > 0 ? files.map((file) => (
                        <details className="output-fold" key={file.path} open={files.length <= 2 || undefined}>
                            <summary className="output-fold-button">
                                <PatchFileHeader file={file} />
                                <ChevronDown className="output-chevron" size={14} aria-hidden="true" />
                            </summary>
                            {file.diff ? (
                                <PatchDiff content={file.diff} addedFile={file.action === 'added'} />
                            ) : (
                                <p className="output-muted">请求未提供差异内容</p>
                            )}
                        </details>
                    )) : <pre className="output-text">{formatRawJsonText(model.rawInput)}</pre>}
                </section>
            )}
            {showOutputSection && (
                <section className="output-section output-result">
                    <div className="output-section-label">结果</div>
                    {model.notice && model.error && <p className="output-muted">{model.notice}</p>}
                    {model.fallbackOutput.kind === 'text' ? (
                        <ToolResultContent content={model.fallbackOutput.text} sessionId={sessionId} spillPath={model.spillPath} />
                    ) : model.fallbackOutput.kind === 'json' ? (
                        <ToolResultContent content={model.fallbackOutput.value} sessionId={sessionId} spillPath={model.spillPath} />
                    ) : (
                        !model.notice && <p className="output-muted">暂无输出</p>
                    )}
                </section>
            )}
        </>
    )
}

/** apply_patch 工具：规范化跨平台路径并呈现完整仪器域 Diff，同时复用至主代理冻结审批预览。 */
export const applyPatchTool = defineLedgerTool<ApplyPatchToolModel>({
    names: ['apply_patch'],
    label: '补丁',
    icon: FileDiff,
    parse: parseApplyPatchTool,
    renderMetrics: (model) => {
        if (model.totalAdded === 0 && model.totalRemoved === 0 && model.files.length <= 1) {
            return null
        }
        return (
            <>
                {model.files.length > 1 && <span className="act-metric-pill">{model.files.length} 文件</span>}
                {model.totalAdded > 0 && <span className="act-metric-pill is-add">+{model.totalAdded}</span>}
                {model.totalRemoved > 0 && <span className="act-metric-pill is-del">-{model.totalRemoved}</span>}
            </>
        )
    },
    renderBody: (model, ctx) => <ApplyPatchToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => {
        const awaitingApproval = model.status === 'awaiting_approval'
        if (model.files.length === 0 && !model.basePath && !model.notice) return null
        return (
            <>
                {model.files.length > 0 && (
                    <span>
                        {awaitingApproval
                            ? `待批准 ${model.files.length} 个文件变更`
                            : model.error
                                ? `${model.files.length} 个目标文件（未应用）`
                                : model.applied
                                    ? `已应用 ${model.files.length} 个文件变更`
                                    : `${model.files.length} 个目标文件`}
                    </span>
                )}
                {(model.totalAdded > 0 || model.totalRemoved > 0) && (
                    <span>+{model.totalAdded} / -{model.totalRemoved}</span>
                )}
                {model.basePath && <span>基准目录 {model.basePath}</span>}
                {model.notice && <span>{model.notice}</span>}
            </>
        )
    },
    approval: {
        getDetails: (model) => (
            model.basePath
                ? [{ label: '目标目录', value: <code>{model.basePath}</code> }]
                : []
        ),
        renderPreview: (model, rawInput) => (
            model.files.length > 0 ? (
                <div className="instrument approval-gate-patch-preview" aria-label="待执行完整冻结补丁差异">
                    {model.files.map((file, index) => (
                        <div className="approval-gate-patch-file" key={`${file.path}-${index}`}>
                            <div className="output-patch-file-bar">
                                <PatchFileHeader file={file} />
                            </div>
                            {file.diff && <PatchDiff content={file.diff} addedFile={file.action === 'added'} />}
                        </div>
                    ))}
                </div>
            ) : (
                <pre className="instrument approval-gate-preview" aria-label="待执行冻结补丁原文">
                    {model.patchText || rawInput}
                </pre>
            )
        ),
    },
})
