import type { ApprovalMode, Failure } from '../../bindings/praxis/core'

export type { Failure } from '../../bindings/praxis/core'

/** 组 A + 组 B：宿主传输、提交与领域数据状态错误码。 */
export type RpcErrorCode =
    | 'invalid_request'
    | 'binding_unavailable'
    | 'request_canceled'
    | 'request_timeout'
    | 'application.startup_failed'
    | 'generic.invalid_value'
    | 'generic.not_found'
    | 'generic.internal_error'
    | 'input.rejected'
    | 'request.conflict'
    | 'execution.storage_error'
    | 'execution.provider_error'
    | 'execution.contract_error'
    | 'configuration.read_failed'
    | 'configuration.invalid'
    | 'project.invalid'
    | 'agent.executing'
    | 'model.not_configured'
    | 'storage.incompatible_version'
    | 'storage.corrupted'

/** 组 C：Run 终态与模型尝试失败码（共 9 项）。 */
export type RunErrorCode =
    | 'execution_timeout'
    | 'execution_provider_error'
    | 'execution_resource_limit'
    | 'execution_storage_error'
    | 'execution_contract_error'
    | 'execution_interrupted'
    | 'request_canceled'
    | 'execution_cancelled'
    | 'execution_failed'

/** 组 D：工具回执失败码（共 8 项）。 */
export type ToolErrorCode =
    | 'invalid_tool_call'
    | 'tool_not_available'
    | 'tool_execution_failed'
    | 'tool_timeout'
    | 'tool_interrupted'
    | 'tool_output_save_failed'
    | 'tool_risk_denied'
    | 'tool_approval_denied'

export type ErrorCode = RpcErrorCode | RunErrorCode | ToolErrorCode

type FailureParams = Readonly<Record<string, unknown>> | null | undefined
type FailureFormatter = (params: FailureParams) => string

function strParam(params: FailureParams, key: string): string {
    const value = params?.[key]
    return typeof value === 'string' && value.trim() ? value.trim() : ''
}

function numParam(params: FailureParams, key: string): number | undefined {
    const value = params?.[key]
    return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}

const resourceLabels: Record<string, string> = {
    project: '项目',
    session: '会话',
    agent: '代理',
    approval: '审批单',
}

const stageLabels: Record<string, string> = {
    iteration: '模型推理',
    summary: '上下文摘要',
    risk_review: '自动风险审核',
}

const approvalLabels: Record<string, string> = {
    ask: '人工确认 (ask)',
    auto: '自动评估 (auto)',
    bypass: '跳过审批 (bypass)',
}

export function formatApprovalModeLabel(mode: ApprovalMode): string {
    return approvalLabels[mode] ?? String(mode)
}

const reasonLabels: Record<string, string> = {
    timeout: '操作超时',
    instance_locked: '已有另一个 Praxis 实例正在运行',
    canceled: '操作已取消',
    interrupted: '执行被中断',
    unconfirmed: '执行结果未确认',
    unknown_model: '引用了未定义的模型',
    missing_credentials: '所选 Provider 缺少有效凭据',
    path_conflict: '该目录已注册为其他项目',
    project_busy: '项目正在变更，请稍后重试',
    sessions_open: '请先关闭该项目的全部会话页签',
    has_sessions: '项目仍有关联会话，请刷新后重试',
    application_closing: '应用正在退出',
    already_exists: '目标已存在，请刷新后重试',
    opening: '会话正在打开，请稍后重试',
    already_open: '会话已打开，请切换到对应页签',
    not_open: '会话未打开，请关闭页签后重新打开',
    not_directory: '目标路径不是有效目录',
    not_active: '项目处于非启用状态',
    archived: '项目已归档',
    deleting: '项目正在删除中',
    closing: '会话正在关闭中',
    title_conflict: '会话标题已更新，请关闭改名窗口，核对新标题后再试',
    already_resolved: '该审批单已处理或已失效',
    disabled: '工具已在配置中禁用',
    not_loaded: '延迟工具尚未加载',
    unauthorized: '超出当前代理的授权范围',
    path_outside_root: '路径超出项目根目录范围',
    symlink_escape: '符号链接指向项目根目录之外',
}

function formatReason(reason: string): string {
    if (!reason) return ''
    return reasonLabels[reason] ?? reason
}

function formatPathField(params: FailureParams): string {
    const path = strParam(params, 'path')
    const field = strParam(params, 'field')
    const offset = numParam(params, 'offset')
    const parts: string[] = []
    if (path) parts.push(`文件 ${path}`)
    if (field) parts.push(`字段 ${field}`)
    if (offset !== undefined) parts.push(`偏移 ${offset}`)
    return parts.join('，')
}

/** 组 A + 组 B 编译期穷尽渲染表（19 项）。 */
export const RPC_ERROR_FORMATTERS: Record<RpcErrorCode, FailureFormatter> = {
    invalid_request: (params) => {
        const field = strParam(params, 'field')
        const reason = formatReason(strParam(params, 'reason'))
        if (field && reason) return `请求参数无效（${field}：${reason}）。`
        if (field) return `请求参数无效：请检查字段 ${field}。`
        if (reason) return `请求参数无效：${reason}。`
        return '请求格式或必填项无效，请检查输入后重试。'
    },
    binding_unavailable: () => '桌面服务连接不可用，请在 Praxis 桌面应用中重试。',
    request_canceled: () => '请求已取消。',
    request_timeout: () => '请求超时，请稍后重试。',
    'application.startup_failed': (params) => {
        const reason = formatReason(strParam(params, 'reason'))
        if (reason) return `应用启动初始化失败（${reason}），请查看 praxis.log 处理后重启应用。`
        return '应用启动初始化失败，请查看本地配置与 praxis.log，修复后重启应用。'
    },
    'generic.invalid_value': (params) => {
        const field = strParam(params, 'field')
        const reason = formatReason(strParam(params, 'reason'))
        if (field && reason) return `参数值无效（${field}：${reason}）。`
        if (field) return `参数值无效：${field}。`
        if (reason) return `参数值无效：${reason}。`
        return '请求包含无效参数值或分页游标越界，请刷新后重试。'
    },
    'generic.not_found': (params) => {
        const resource = resourceLabels[strParam(params, 'resource')] || '目标资源'
        return `未找到对应的${resource}，可能已被删除、关闭或已失效。`
    },
    'generic.internal_error': () => '内部错误导致操作未完成，请查看 praxis.log 了解详情后重试。',
    'input.rejected': (params) => strParam(params, 'message') || '输入未通过检查，请修改后重新提交。',
    'request.conflict': (params) => {
        const resource = resourceLabels[strParam(params, 'resource')]
        const reason = formatReason(strParam(params, 'reason'))
        if (reason) return `操作冲突：${reason}。`
        if (resource) return `${resource}状态发生变更或存在并发冲突，请刷新后重试。`
        return '存在并发冲突或重复操作，请刷新后重试。'
    },
    'execution.storage_error': () => '本地磁盘、数据库或日志读写失败，请检查磁盘空间与文件权限。',
    'execution.provider_error': (params) => {
        const status = numParam(params, 'httpStatus')
        const reason = formatReason(strParam(params, 'reason'))
        const details = [status !== undefined ? `HTTP ${status}` : '', reason].filter(Boolean).join('，')
        return details
            ? `模型服务商请求失败（${details}），请检查网络、代理或服务商状态。`
            : '模型服务商请求失败，请检查网络、代理或服务商配置。'
    },
    'execution.contract_error': () => '模型请求或响应不符合协议契约，请检查模型配置或查看 praxis.log。',
    'configuration.read_failed': (params) => {
        const path = strParam(params, 'path')
        return path
            ? `无法读取配置文件 ${path}，请检查文件是否存在及读取权限，修复后重启应用。`
            : '无法读取本地配置文件，请检查 .praxis/config/ 目录权限，修复后重启应用。'
    },
    'configuration.invalid': (params) => {
        const location = formatPathField(params)
        const providerId = strParam(params, 'providerId')
        const reason = formatReason(strParam(params, 'reason'))
        const extras = [
            location,
            providerId ? `Provider ${providerId}` : '',
            reason,
        ].filter(Boolean).join('；')
        return extras
            ? `本地配置无效（${extras}）。请修改对应配置文件后重启 Praxis。`
            : '本地配置内容无效或缺少必需角色/凭据，请检查 .praxis/config/ 后重启 Praxis。'
    },
    'project.invalid': (params) => {
        const field = strParam(params, 'field')
        const reason = formatReason(strParam(params, 'reason'))
        if (reason) return `项目状态或目录无效：${reason}。`
        if (field) return `项目配置无效，请检查字段 ${field}。`
        return '项目目录不可访问或项目处于已归档状态，无法执行该操作。'
    },
    'agent.executing': () => '当前会话正在执行主任务，请等待完成或先点击停止后再发送（已保留当前草稿）。',
    'model.not_configured': (params) => {
        const providerId = strParam(params, 'providerId')
        const modelId = strParam(params, 'modelId')
        if (providerId && modelId) {
            return `所选模型 ${providerId}/${modelId} 不可用，请重新选择模型或检查 .praxis/config/models.json 后重启应用。`
        }
        return '尚未配置可用模型或所选模型无效，请编辑 .praxis/config/models.json 与 auth.json 后重启应用。'
    },
    'storage.incompatible_version': (params) => {
        const path = strParam(params, 'path')
        const version = numParam(params, 'version')
        const detail = [path ? `文件 ${path}` : '', version !== undefined ? `版本 ${version}` : ''].filter(Boolean).join('，')
        return detail
            ? `历史数据版本不受当前应用支持（${detail}），原文件已完整保留未改动。`
            : '历史数据版本不受当前应用支持，原文件已完整保留未改动。'
    },
    'storage.corrupted': (params) => {
        const path = strParam(params, 'path')
        return path
            ? `检测到损坏的数据文件（${path}），原文件已完整保留未改动，请核查后处理。`
            : '检测到损坏的历史或项目数据文件，原文件已完整保留未改动。'
    },
}

/** 组 C 编译期穷尽渲染表（9 项）。 */
export const RUN_ERROR_FORMATTERS: Record<RunErrorCode, FailureFormatter> = {
    execution_timeout: (params) => {
        const stage = stageLabels[strParam(params, 'stage')]
        return stage ? `${stage}超时，本次执行已终止。` : '模型请求或执行超时，本次执行已终止。'
    },
    execution_provider_error: (params) => {
        const status = numParam(params, 'httpStatus')
        const reason = formatReason(strParam(params, 'reason'))
        const details = [status !== undefined ? `HTTP ${status}` : '', reason].filter(Boolean).join('，')
        return details
            ? `模型服务商调用失败（${details}）。`
            : '模型服务商调用失败（已达重试上限或不可重试）。'
    },
    execution_resource_limit: (params) => {
        const limit = numParam(params, 'limit')
        return limit !== undefined
            ? `必留上下文或固定开销超出所选模型窗口上限（${limit} tokens），请精简输入或切换更大上下文窗口的模型。`
            : '必留上下文超出所选模型窗口上限，请精简输入或切换更大上下文窗口的模型。'
    },
    execution_storage_error: () => '执行期间历史落盘或终态刷盘失败，请检查本地磁盘状态。',
    execution_contract_error: () => '模型请求编码或上游响应不符合协议契约，请查看 praxis.log。',
    execution_interrupted: () => '任务因异常退出或中断恢复而终止，已保留中断前的全部进展。',
    request_canceled: () => '任务已被用户手动停止。',
    execution_cancelled: () => '任务已随会话关闭、主任务停止或外部取消而终止。',
    execution_failed: () => '任务执行失败，请查看上下文或 praxis.log。',
}

/** 组 D 编译期穷尽渲染表（8 项）。 */
export const TOOL_ERROR_FORMATTERS: Record<ToolErrorCode, FailureFormatter> = {
    invalid_tool_call: (params) => {
        const field = strParam(params, 'field')
        const reason = formatReason(strParam(params, 'reason'))
        if (field && reason) return `工具调用参数无效（${field}：${reason}）。`
        if (reason) return `工具调用无效：${reason}。`
        if (field) return `工具参数 ${field} 缺失或非法。`
        return '工具调用参数非法或路径超出项目根目录。'
    },
    tool_not_available: (params) => {
        const reason = formatReason(strParam(params, 'reason'))
        return reason ? `工具不可用：${reason}。` : '该工具未注册、已禁用、尚未加载或超出代理权限。'
    },
    tool_execution_failed: (params) => {
        const reason = formatReason(strParam(params, 'reason'))
        return reason ? `工具执行失败：${reason}。` : '工具执行失败，请查看下方返回详情。'
    },
    tool_timeout: () => '工具执行超过等待上限，已返回的部分输出保留在下方。',
    tool_interrupted: (params) => {
        const reason = strParam(params, 'reason')
        switch (reason) {
            case 'canceled':
                return '工具执行已取消。'
            case 'unconfirmed':
                return '工具执行结果未确认，请核查本地状态。'
            case 'interrupted':
            default:
                return '工具执行被中断。'
        }
    },
    tool_output_save_failed: () => '工具超长输出写入临时转存文件失败，仅展示截断摘要。',
    tool_risk_denied: () => '自动风险审核判定该操作存在高风险，已自动拦截。',
    tool_approval_denied: () => '用户已拒绝本次工具调用。',
}

export function isRpcErrorCode(code: string): code is RpcErrorCode {
    return Object.prototype.hasOwnProperty.call(RPC_ERROR_FORMATTERS, code)
}

export function isRunErrorCode(code: string): code is RunErrorCode {
    return Object.prototype.hasOwnProperty.call(RUN_ERROR_FORMATTERS, code)
}

export function isToolErrorCode(code: string): code is ToolErrorCode {
    return Object.prototype.hasOwnProperty.call(TOOL_ERROR_FORMATTERS, code)
}

export function formatRpcFailure(failure: Failure): string {
    const code = typeof failure.code === 'string' ? failure.code : ''
    if (isRpcErrorCode(code)) {
        return RPC_ERROR_FORMATTERS[code](failure.params)
    }
    return '操作未能完成，请重试或查看 praxis.log。'
}

export function formatRunFailure(failure: Failure): string {
    const code = typeof failure.code === 'string' ? failure.code : ''
    if (isRunErrorCode(code)) {
        return RUN_ERROR_FORMATTERS[code](failure.params)
    }
    return '任务执行未正常完成，请查看 praxis.log。'
}

export function formatToolFailure(failure: Failure): string {
    const code = typeof failure.code === 'string' ? failure.code : ''
    if (isToolErrorCode(code)) {
        return TOOL_ERROR_FORMATTERS[code](failure.params)
    }
    return '工具调用未完成。'
}

export function formatFailure(failure: Failure): string {
    const code = typeof failure.code === 'string' ? failure.code : ''
    if (isRpcErrorCode(code)) return RPC_ERROR_FORMATTERS[code](failure.params)
    if (isRunErrorCode(code)) return RUN_ERROR_FORMATTERS[code](failure.params)
    if (isToolErrorCode(code)) return TOOL_ERROR_FORMATTERS[code](failure.params)
    return '操作未能完成，请重试或查看 praxis.log。'
}

/** 前端唯一结构化错误载体，严格承载稳定码、受控白名单 params 与本地化文案。 */
export class AppError extends Error {
    readonly code: ErrorCode
    readonly params?: Readonly<Record<string, unknown>>

    constructor(code: ErrorCode, params?: Readonly<Record<string, unknown>>, message?: string) {
        const failure: Failure = params ? { code, params: Object.assign({}, params) } : { code }
        const resolvedMessage = message || formatFailure(failure)
        super(resolvedMessage)
        this.name = 'AppError'
        this.code = code
        this.params = params
    }
}

export function failureToAppError(failure: Failure): AppError {
    const rawCode = typeof failure.code === 'string' ? failure.code : ''
    const code: ErrorCode = isRpcErrorCode(rawCode) || isRunErrorCode(rawCode) || isToolErrorCode(rawCode)
        ? rawCode
        : 'generic.internal_error'
    return new AppError(code, failure.params ?? undefined, formatFailure(failure))
}
