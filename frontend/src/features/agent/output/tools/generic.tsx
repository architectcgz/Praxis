import { Wrench } from 'lucide-react'
import { CopyIconButton } from '../CopyIconButton'
import {
    buildGenericOutput,
    defineLedgerTool,
    formatByteSize,
    formatJsonValue,
    formatRawJsonText,
    normalizeDisplayPath,
    readNumber,
    readString,
    readStringArray,
    type GenericToolOutput,
    type JsonObject,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'
import { ToolInputFields, ToolResultContent } from './shared'

const GENERIC_TOOL_LABELS: Record<string, string> = {
    search_files: '搜索',
    list_tools: '发现工具',
    load_tools: '加载工具',
    list_subagents: '子代理状态',
    list_subagent_definitions: '代理角色',
    list_agent_definitions: '代理角色',
}

type GenericToolModel = ToolPanelModel & {
    hasInput: boolean
    inputFields: JsonObject
    rawInput: string
    output: GenericToolOutput
    resultSize?: number
    nextOffset?: number
    spillPath?: string
    truncated: boolean
}

function parseGenericTool(base: ToolBaseState): GenericToolModel {
    const label = GENERIC_TOOL_LABELS[base.name] || base.name || '工具'
    const result = base.resultObj ?? {}
    const loadedNames = base.name === 'load_tools' ? readStringArray(base.inputObj, 'names') : []
    const pattern = readString(base.inputObj, 'pattern').trim()
    const genericPath = normalizeDisplayPath(readString(base.inputObj, 'path'))
    const summary = loadedNames.length > 0
        ? loadedNames.join(', ')
        : pattern
            ? (genericPath ? `${pattern} · ${genericPath}` : pattern)
            : genericPath || label

    const resultSize = readNumber(result, 'size')
    const nextOffset = readNumber(result, 'nextOffset')
    const truncated = result.truncated === true || nextOffset !== undefined || Boolean(base.spillPath)

    return {
        name: base.name || '工具',
        label,
        summary,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        hasInput: base.hasInput,
        inputFields: base.inputObj,
        rawInput: base.rawInput,
        output: buildGenericOutput(base.resultObj, base.resultText),
        resultSize,
        nextOffset,
        spillPath: base.spillPath,
        truncated,
    }
}

function GenericToolBody({ model, sessionId }: { model: GenericToolModel; sessionId?: string }) {
    const awaitingApproval = model.status === 'awaiting_approval'
    const hasStructuredInput = Object.keys(model.inputFields).length > 0

    return (
        <>
            {model.hasInput && (
                <section className="output-section output-input">
                    <div className="output-section-head">
                        <span className="output-section-label">参数</span>
                        <CopyIconButton
                            className="instrument-copy-button"
                            copiedLabel="参数已复制"
                            label="复制工具参数"
                            getText={() => formatRawJsonText(model.rawInput)}
                        />
                    </div>
                    {hasStructuredInput
                        ? <ToolInputFields fields={model.inputFields} />
                        : <pre className="output-text">{formatRawJsonText(model.rawInput)}</pre>}
                </section>
            )}
            {!awaitingApproval && (
                <section className="output-section output-result">
                    <div className="output-section-head">
                        <span className="output-section-label">输出</span>
                        {model.output.kind !== 'empty' && (
                            <CopyIconButton
                                className="instrument-copy-button"
                                copiedLabel="输出已复制"
                                label="复制工具输出"
                                getText={() => (
                                    model.output.kind === 'text'
                                        ? model.output.text
                                        : model.output.kind === 'json'
                                            ? formatJsonValue(model.output.value)
                                            : ''
                                )}
                            />
                        )}
                    </div>
                    {!model.hasResult ? (
                        <p className="output-muted">{model.status === 'running' ? '正在执行，等待工具返回结果…' : '暂无输出'}</p>
                    ) : model.output.kind === 'text' ? (
                        <ToolResultContent
                            content={model.output.text}
                            sessionId={sessionId}
                            spillPath={model.spillPath}
                        />
                    ) : model.output.kind === 'json' ? (
                        <ToolResultContent
                            content={model.output.value}
                            sessionId={sessionId}
                            spillPath={model.spillPath}
                        />
                    ) : model.spillPath ? (
                        <ToolResultContent
                            content=""
                            sessionId={sessionId}
                            spillPath={model.spillPath}
                        />
                    ) : (
                        <p className="output-muted">{model.notice || '暂无输出'}</p>
                    )}
                </section>
            )}
        </>
    )
}

/** 未注册专属 UI 的通用兜底工具实现：按结构化参数与自适应回执渲染。 */
export const genericTool = defineLedgerTool<GenericToolModel>({
    names: [],
    label: '工具',
    icon: Wrench,
    parse: parseGenericTool,
    renderMetrics: (model) => {
        if (model.resultSize === undefined && !model.truncated) return null
        return (
            <>
                {model.resultSize !== undefined && <span className="act-metric-pill">{formatByteSize(model.resultSize)}</span>}
                {model.truncated && <span className="act-metric-pill">已截断</span>}
            </>
        )
    },
    renderBody: (model, ctx) => <GenericToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => {
        if (model.resultSize === undefined && model.nextOffset === undefined && !model.notice) {
            return null
        }
        return (
            <>
                {model.resultSize !== undefined && <span>{formatByteSize(model.resultSize)}</span>}
                {model.nextOffset !== undefined && <span>已截断 · 下一字节偏移 {model.nextOffset}</span>}
                {model.notice && <span>{model.notice}</span>}
            </>
        )
    },
    approval: {
        getDetails: (model) => {
            const path = typeof model.inputFields.path === 'string'
                ? normalizeDisplayPath(model.inputFields.path)
                : ''
            return path ? [{ label: '目标路径', value: <code>{path}</code> }] : []
        },
    },
})
