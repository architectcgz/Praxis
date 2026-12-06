import type { ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'
import {
    formatToolFailure,
    isToolErrorCode,
    type Failure,
    type ToolErrorCode,
} from '../../../../api'
import type { AgentDirectory } from '../../types'

export type JsonPrimitive = string | number | boolean | null
export type JsonValue = JsonPrimitive | JsonValue[] | { [key: string]: JsonValue }
export type JsonObject = { [key: string]: JsonValue }

export type ToolStatus =
    | 'queued'
    | 'awaiting_approval'
    | 'running'
    | 'completed'
    | 'failed'
    | 'timeout'
    | 'cancelled'
    | 'retrying'
    | 'blocked'
    | 'info'
    | 'unknown'

export type ToolLayout = 'ledger' | 'standalone'

export type ToolCallInput = {
    name: string
    input?: string
}

export type ToolResultInput = {
    text: string
    error?: Failure
}

export type GenericToolOutput =
    | { kind: 'empty' }
    | { kind: 'text'; text: string }
    | { kind: 'json'; value: JsonObject }

/**
 * 通用工具框架在边界一次性解析出的基础状态：
 * - 原始 JSON 入参与回执只在此处解析一次，具体工具直接消费强类型字段；
 * - 工具失败/拒绝/超时/中断状态严格依据组 D 错误码映射，严禁在工具内对输出正文做正则猜错。
 */
export type ToolBaseState = {
    name: string
    rawInput: string
    inputObj: JsonObject
    hasInput: boolean
    hasResult: boolean
    resultText: string
    resultObj?: JsonObject
    error?: Failure
    status: ToolStatus
    statusLabel?: string
    notice: string
    spillPath?: string
}

/** 所有具体工具解析产出的最小公共视图模型。 */
export type ToolPanelModel = {
    name: string
    label: string
    summary: string
    status: ToolStatus
    statusLabel?: string
    notice: string
    error?: Failure
    hasResult: boolean
}

export type ToolRenderContext = {
    sessionId?: string
    agentDirectory?: AgentDirectory
    onOpenSubagent?: (id: string) => void
}

export type ToolStandaloneRenderContext = ToolRenderContext & {
    duration?: ReactNode
}

export type ToolApprovalDetail = {
    label: string
    value: ReactNode
}

/** 可选的审批预览适配：由具体工具提供冻结参数明细与自定义预览，缺省回退至格式化 JSON 原文。 */
export type ToolApprovalSpec<TModel extends ToolPanelModel> = {
    getDetails?: (model: TModel) => ToolApprovalDetail[]
    renderPreview?: (model: TModel, rawInput: string) => ReactNode
}

/** 纳入通用细线工具面板（.acts）的具体工具声明。 */
export type LedgerToolSpec<TModel extends ToolPanelModel> = {
    names: readonly string[]
    label: string
    icon: LucideIcon
    parse: (base: ToolBaseState) => TModel
    shouldOpenByDefault?: (model: TModel) => boolean
    renderMetrics?: (model: TModel) => ReactNode
    renderBody: (model: TModel, ctx: ToolRenderContext) => ReactNode
    renderFooter?: (model: TModel) => ReactNode
    approval?: ToolApprovalSpec<TModel>
}

/** 独立于普通工具账本渲染的具体工具声明（例如主子协作委派与汇报卡片）。 */
export type StandaloneToolSpec<TModel extends ToolPanelModel> = {
    names: readonly string[]
    label: string
    parse: (base: ToolBaseState) => TModel
    renderCard: (model: TModel, ctx: ToolStandaloneRenderContext) => ReactNode
    approval?: ToolApprovalSpec<TModel>
}

export type ResolvedLedgerTool = {
    layout: 'ledger'
    name: string
    label: string
    icon: LucideIcon
    summary: string
    status: ToolStatus
    statusLabel?: string
    openByDefault: boolean
    renderMetrics: () => ReactNode
    renderBody: (ctx: ToolRenderContext) => ReactNode
    renderFooter: () => ReactNode
    getApprovalDetails: () => ToolApprovalDetail[]
    renderApprovalPreview: () => ReactNode
}

export type ResolvedStandaloneTool = {
    layout: 'standalone'
    name: string
    label: string
    summary: string
    status: ToolStatus
    statusLabel?: string
    renderCard: (ctx: ToolStandaloneRenderContext) => ReactNode
    getApprovalDetails: () => ToolApprovalDetail[]
    renderApprovalPreview: () => ReactNode
}

export type ResolvedTool = ResolvedLedgerTool | ResolvedStandaloneTool

export type RegisteredTool = {
    readonly names: readonly string[]
    readonly layout: ToolLayout
    readonly label: string
    resolve: (base: ToolBaseState) => ResolvedTool
}

/** 组 D 7 个稳定工具错误码的编译期穷尽状态映射（严禁对工具输出做正则猜错）。 */
const TOOL_ERROR_STATUS_MAP: Record<ToolErrorCode, (failure: Failure) => { status: ToolStatus; statusLabel?: string }> = {
    invalid_tool_call: () => ({ status: 'failed', statusLabel: '参数无效' }),
    tool_not_available: () => ({ status: 'blocked', statusLabel: '不可用' }),
    tool_execution_failed: () => ({ status: 'failed', statusLabel: '失败' }),
    tool_interrupted: (failure) => {
        const reason = typeof failure.params?.reason === 'string' ? failure.params.reason : ''
        if (reason === 'timeout') return { status: 'timeout', statusLabel: '超时' }
        if (reason === 'canceled') return { status: 'cancelled', statusLabel: '已取消' }
        if (reason === 'unconfirmed') return { status: 'unknown', statusLabel: '结果未确认' }
        return { status: 'cancelled', statusLabel: '已中断' }
    },
    tool_output_save_failed: () => ({ status: 'failed', statusLabel: '转存失败' }),
    tool_risk_denied: () => ({ status: 'blocked', statusLabel: '风险拦截' }),
    tool_approval_denied: () => ({ status: 'blocked', statusLabel: '已拒绝' }),
}

/** 进行中、失败、超时与待批准默认展开，其余保持折叠，避免长会话被输出淹没。 */
export function isOpenByDefault(status: ToolStatus): boolean {
    return status === 'running' || status === 'failed' || status === 'timeout' || status === 'awaiting_approval'
}

/** 注册纳入通用工具面板的账本工具，在注册边界擦除内部模型泛型并保留强类型实现。 */
export function defineLedgerTool<TModel extends ToolPanelModel>(
    spec: LedgerToolSpec<TModel>,
): RegisteredTool {
    return {
        names: spec.names,
        layout: 'ledger',
        label: spec.label,
        resolve(base) {
            const model = spec.parse(base)
            return {
                layout: 'ledger',
                name: model.name,
                label: model.label || spec.label || model.name || '工具',
                icon: spec.icon,
                summary: model.summary,
                status: model.status,
                statusLabel: model.statusLabel,
                openByDefault: spec.shouldOpenByDefault
                    ? spec.shouldOpenByDefault(model)
                    : isOpenByDefault(model.status),
                renderMetrics: () => spec.renderMetrics?.(model) ?? null,
                renderBody: (ctx) => spec.renderBody(model, ctx),
                renderFooter: () => spec.renderFooter?.(model) ?? null,
                getApprovalDetails: () => spec.approval?.getDetails?.(model) ?? [],
                renderApprovalPreview: () => spec.approval?.renderPreview?.(model, base.rawInput) ?? null,
            }
        },
    }
}

/** 注册独立卡片布局的工具，在注册边界擦除内部模型泛型并保留强类型实现。 */
export function defineStandaloneTool<TModel extends ToolPanelModel>(
    spec: StandaloneToolSpec<TModel>,
): RegisteredTool {
    return {
        names: spec.names,
        layout: 'standalone',
        label: spec.label,
        resolve(base) {
            const model = spec.parse(base)
            return {
                layout: 'standalone',
                name: model.name,
                label: model.label || spec.label || model.name || '工具',
                summary: model.summary,
                status: model.status,
                statusLabel: model.statusLabel,
                renderCard: (ctx) => spec.renderCard(model, ctx),
                getApprovalDetails: () => spec.approval?.getDetails?.(model) ?? [],
                renderApprovalPreview: () => spec.approval?.renderPreview?.(model, base.rawInput) ?? null,
            }
        },
    }
}

/** 将原始工具调用与回执在边界一次解码为通用 ToolBaseState，供具体工具直接消费。 */
export function buildToolBaseState(
    call: ToolCallInput,
    resultView?: ToolResultInput,
    pendingStatus: ToolStatus = 'running',
): ToolBaseState {
    const name = call.name || ''
    const rawInput = call.input ?? ''
    const inputObj = parseJsonObject(call.input) ?? {}
    const resultText = resultView?.text ?? ''
    const resultObj = parseJsonObject(resultView?.text)
    const spillPath = resultObj ? extractSpillPath(resultObj) : undefined
    const baseState = resolveBaseStatus(resultView, pendingStatus)

    return {
        name,
        rawInput,
        inputObj,
        hasInput: call.input !== undefined,
        hasResult: resultView !== undefined,
        resultText,
        resultObj,
        error: resultView?.error,
        status: baseState.status,
        statusLabel: baseState.statusLabel,
        notice: baseState.notice,
        spillPath,
    }
}

/** 将字节数格式化为紧凑可读文本（UTF-8 字节语义）。 */
export function formatByteSize(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes < 0) return '0 字节'
    if (bytes < 1024) return `${bytes} 字节`
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes >= 10 * 1024 ? 0 : 1)} KiB`
    return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`
}

/** 规范化展示路径：统一将 Windows 反斜杠转为正斜杠，保持与项目相对路径一致。 */
export function normalizeDisplayPath(raw: string): string {
    const trimmed = raw.trim()
    if (!trimmed) return ''
    return trimmed.replace(/\\/g, '/').replace(/^\.\//, '')
}

export function isJsonObject(value: JsonValue | undefined): value is JsonObject {
    return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function formatJsonValue(value: JsonValue): string {
    try {
        return JSON.stringify(value, null, 2) || '{}'
    } catch {
        return String(value)
    }
}

/** 仅在复制或纯文本降级展示瞬间做懒格式化，避免在渲染热路径上提前序列化。 */
export function formatRawJsonText(raw: string): string {
    if (!raw.trim()) return ''
    try {
        const parsed = JSON.parse(raw) as JsonValue
        return JSON.stringify(parsed, null, 2) || raw
    } catch {
        return raw
    }
}

export function readString(obj: JsonObject, key: string): string {
    const value = obj[key]
    return typeof value === 'string' ? value : ''
}

export function readNumber(obj: JsonObject, key: string): number | undefined {
    const value = obj[key]
    return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}

export function readStringArray(obj: JsonObject, key: string): string[] {
    const value = obj[key]
    if (!Array.isArray(value)) return []
    return value.filter((item): item is string => typeof item === 'string')
}

export function extractPrimaryText(result: JsonObject): string | undefined {
    if (typeof result.output === 'string') return result.output
    if (typeof result.content === 'string') return result.content
    if (typeof result.message === 'string') return result.message
    return undefined
}

export function buildGenericOutput(
    resultObj: JsonObject | undefined,
    resultText: string,
): GenericToolOutput {
    if (resultObj) {
        const primary = extractPrimaryText(resultObj)
        if (primary !== undefined) {
            return primary ? { kind: 'text', text: primary } : { kind: 'empty' }
        }
        if (Object.keys(resultObj).length > 0) {
            return { kind: 'json', value: resultObj }
        }
    }
    if (resultText) {
        return { kind: 'text', text: resultText }
    }
    return { kind: 'empty' }
}

function parseJsonObject(raw?: string): JsonObject | undefined {
    if (raw === undefined) return undefined
    const trimmed = raw.trim()
    if (!trimmed.startsWith('{') || !trimmed.endsWith('}')) return undefined
    try {
        const parsed = JSON.parse(trimmed) as JsonValue
        return isJsonObject(parsed) ? parsed : undefined
    } catch {
        return undefined
    }
}

function extractSpillPath(result: JsonObject): string | undefined {
    const raw = readString(result, 'outputFile')
        || readString(result, 'spillPath')
        || readString(result, 'savedPath')
        || readString(result, 'fullOutputPath')
    return raw ? normalizeDisplayPath(raw) : undefined
}

function resolveBaseStatus(
    resultView: ToolResultInput | undefined,
    pendingStatus: ToolStatus,
): { status: ToolStatus; statusLabel?: string; notice: string } {
    const failure = resultView?.error
    if (failure) {
        const code = typeof failure.code === 'string' ? failure.code : ''
        if (isToolErrorCode(code)) {
            const mapped = TOOL_ERROR_STATUS_MAP[code](failure)
            return {
                status: mapped.status,
                statusLabel: mapped.statusLabel,
                notice: formatToolFailure(failure),
            }
        }
        return {
            status: 'failed',
            statusLabel: '失败',
            notice: formatToolFailure(failure),
        }
    }
    return {
        status: resultView === undefined ? pendingStatus : 'completed',
        statusLabel: undefined,
        notice: '',
    }
}
