import type { StopRunRequest } from '../../bindings/praxis/wails/bindings'
import { getCommandBinding } from './bindings'
import { parseToolCallInput, type ToolCallInput } from './tools'

export type StartRunRequest = {
    submissionId: string
    sessionId: string
    prompt: string
    providerId: string
    modelId: string
    reasoningLevel: string
}

/** 本次输入携带当前模型选择，后端直接启动一次执行。 */
export function startRun(request: StartRunRequest) {
    return getCommandBinding().StartRun(request)
}

/** 停止指定 Run。 */
export function stopRun(request: StopRunRequest) {
    return getCommandBinding().StopRun(request)
}

export type ToolCancelRequest = { sessionId: string; agentId: string; runId: string; callId: string }

export function stopToolCall({ sessionId, agentId, runId, callId }: ToolCancelRequest) {
    return getCommandBinding().StopToolCall({ sessionId, agentId, runId, callId })
}

export type ToolDecisionRequest = { sessionId: string; agentId: string; runId: string; callId: string }
export type RawToolApproval = ToolDecisionRequest & {
    name: string
    ruleId: string
    arguments: string
    action: string
    riskVerdict: string
    riskReason: string
}
/** 待授权记录携带完整冻结参数与审核结论，展示字段不随授权决策提交。 */
export type ToolApproval = ToolDecisionRequest & ToolCallInput & {
    ruleId: string
    action: string
    riskVerdict: string
    riskReason: string
}

export function parseToolApproval(value: RawToolApproval): ToolApproval {
    return { ...value, ...parseToolCallInput(value.name, value.arguments) }
}

export function approveToolCall(request: ToolDecisionRequest) {
    return getCommandBinding().ApproveToolCall(toolDecisionRequest(request))
}

export function denyToolCall(request: ToolDecisionRequest) {
    return getCommandBinding().DenyToolCall(toolDecisionRequest(request))
}

/** 审批只提交调用身份，展示字段不参与决策请求。 */
function toolDecisionRequest({ sessionId, agentId, runId, callId }: ToolDecisionRequest): ToolDecisionRequest {
    return { sessionId, agentId, runId, callId }
}
