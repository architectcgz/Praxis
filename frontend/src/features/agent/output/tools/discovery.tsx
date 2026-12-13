import { PackageCheck, Wrench } from 'lucide-react'
import {
    buildGenericOutput,
    defineLedgerTool,
    isJsonObject,
    readString,
    readStringArray,
    type GenericToolOutput,
    type JsonValue,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'
import { SpillPathBanner, ToolResultContent } from './shared'

type DiscoveryToolKind = 'list' | 'load'

type DiscoveredToolItem = {
    name: string
    description: string
    loaded: boolean
}

type DiscoveryToolModel = ToolPanelModel & {
    kind: DiscoveryToolKind
    requestedNames: string[]
    hasStructuredTools: boolean
    tools: DiscoveredToolItem[]
    loadedTools: DiscoveredToolItem[]
    deferredTools: DiscoveredToolItem[]
    fallbackOutput: GenericToolOutput
    spillPath?: string
}

function parseDiscoveredTools(raw: JsonValue | undefined): DiscoveredToolItem[] | undefined {
    if (!Array.isArray(raw)) return undefined
    const items: DiscoveredToolItem[] = []
    for (const item of raw) {
        if (!isJsonObject(item)) continue
        const name = readString(item, 'name').trim()
        if (!name) continue
        items.push({
            name,
            description: readString(item, 'description').replace(/\s+/g, ' ').trim(),
            loaded: item.loaded === true,
        })
    }
    return items
}

function parseDiscoveryTool(base: ToolBaseState): DiscoveryToolModel {
    const kind: DiscoveryToolKind = base.name === 'load_tools' ? 'load' : 'list'
    const label = kind === 'load' ? '加载工具' : '发现工具'
    const requestedNames = kind === 'load' ? readStringArray(base.inputObj, 'names') : []
    const parsedTools = parseDiscoveredTools(base.resultObj?.tools)
    const hasStructuredTools = parsedTools !== undefined
    const tools = parsedTools ?? []
    const loadedTools = tools.filter((item) => item.loaded)
    const deferredTools = tools.filter((item) => !item.loaded)

    const summary = kind === 'load'
        ? (requestedNames.length > 0
            ? requestedNames.join(', ')
            : tools.length > 0
                ? tools.map((item) => item.name).join(', ')
                : '延迟工具')
        : (hasStructuredTools ? `共 ${tools.length} 个工具` : '工具目录')

    return {
        name: base.name || (kind === 'load' ? 'load_tools' : 'list_tools'),
        label,
        summary,
        status: base.status,
        statusLabel: base.statusLabel,
        notice: base.notice,
        error: base.error,
        hasResult: base.hasResult,
        kind,
        requestedNames,
        hasStructuredTools,
        tools,
        loadedTools,
        deferredTools,
        fallbackOutput: hasStructuredTools ? { kind: 'empty' } : buildGenericOutput(base.resultObj, base.resultText),
        spillPath: base.spillPath,
    }
}

function renderDiscoveryMetrics(model: DiscoveryToolModel) {
    if (model.kind === 'load') {
        const count = model.hasStructuredTools ? model.tools.length : model.requestedNames.length
        return count > 0 ? <span className="act-metric-pill">{count} 项</span> : null
    }
    if (!model.hasStructuredTools) return null
    return (
        <>
            {model.loadedTools.length > 0 && (
                <span className="act-metric-pill">{model.loadedTools.length} 已加载</span>
            )}
            {model.deferredTools.length > 0 && (
                <span className="act-metric-pill">{model.deferredTools.length} 按需</span>
            )}
        </>
    )
}

function ToolCatalogGroup({
    title,
    items,
    deferred = false,
}: {
    title: string
    items: readonly DiscoveredToolItem[]
    deferred?: boolean
}) {
    if (items.length === 0) return null
    return (
        <section className="tool-catalog-section">
            <div className="tool-catalog-head">
                <span className="tool-catalog-label">
                    <span className={`tool-catalog-dot${deferred ? ' is-deferred' : ''}`} aria-hidden="true" />
                    <span>{title} · {items.length}</span>
                </span>
            </div>
            <ul className="tool-catalog-list">
                {items.map((item) => (
                    <li className={`tool-catalog-row${deferred ? ' is-deferred' : ''}`} key={item.name}>
                        <span className="tool-catalog-name" title={item.name}>{item.name}</span>
                        <span className="tool-catalog-desc" title={item.description || undefined}>
                            {item.description || '无描述'}
                        </span>
                    </li>
                ))}
            </ul>
        </section>
    )
}

function DiscoveryToolBody({ model, sessionId }: { model: DiscoveryToolModel; sessionId?: string }) {
    if (model.status === 'awaiting_approval') return null

    if (!model.hasResult) {
        return (
            <section className="output-section">
                <p className="output-muted">
                    {model.status === 'running'
                        ? (model.kind === 'load' ? '正在加载工具…' : '正在获取工具目录…')
                        : '暂无输出'}
                </p>
            </section>
        )
    }

    if (model.hasStructuredTools) {
        return (
            <>
                {model.spillPath && <SpillPathBanner sessionId={sessionId} path={model.spillPath} />}
                {model.tools.length === 0 ? (
                    <section className="output-section">
                        <p className="output-muted">{model.kind === 'load' ? '未加载任何工具' : '当前无可用工具'}</p>
                    </section>
                ) : model.kind === 'load' ? (
                    <ToolCatalogGroup title="本次已加载" items={model.tools} />
                ) : (
                    <>
                        <ToolCatalogGroup title="已加载" items={model.loadedTools} />
                        <ToolCatalogGroup title="按需加载" items={model.deferredTools} deferred />
                    </>
                )}
            </>
        )
    }

    return (
        <section className="output-section">
            {model.fallbackOutput.kind === 'text' ? (
                <ToolResultContent content={model.fallbackOutput.text} sessionId={sessionId} spillPath={model.spillPath} />
            ) : model.fallbackOutput.kind === 'json' ? (
                <ToolResultContent content={model.fallbackOutput.value} sessionId={sessionId} spillPath={model.spillPath} />
            ) : model.spillPath ? (
                <ToolResultContent content="" sessionId={sessionId} spillPath={model.spillPath} />
            ) : (
                <p className="output-muted">{model.notice || '暂无输出'}</p>
            )}
        </section>
    )
}

const listToolsTool = defineLedgerTool<DiscoveryToolModel>({
    names: ['list_tools'],
    label: '发现工具',
    icon: Wrench,
    parse: parseDiscoveryTool,
    renderMetrics: renderDiscoveryMetrics,
    renderBody: (model, ctx) => <DiscoveryToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => (model.notice ? <span>{model.notice}</span> : null),
})

const loadToolsTool = defineLedgerTool<DiscoveryToolModel>({
    names: ['load_tools'],
    label: '加载工具',
    icon: PackageCheck,
    parse: parseDiscoveryTool,
    renderMetrics: renderDiscoveryMetrics,
    renderBody: (model, ctx) => <DiscoveryToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => (model.notice ? <span>{model.notice}</span> : null),
})

/** 工具目录发现与延迟工具加载（list_tools / load_tools）：以精简双列清册展示名称与单行截断描述。 */
export const discoveryTools = [listToolsTool, loadToolsTool] as const
