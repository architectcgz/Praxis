import { applyPatchTool } from './applyPatch'
import { terminalTool } from './terminal'
import {
    buildToolBaseState,
    type RegisteredTool,
    type ResolvedTool,
    type ToolCallInput,
    type ToolLayout,
    type ToolResultInput,
    type ToolStatus,
} from './definition'
import { discoveryTools } from './discovery'
import { genericTool } from './generic'
import { readFileTool } from './readFile'
import { subagentTools } from './subagent'

const REGISTERED_TOOLS: readonly RegisteredTool[] = [
    terminalTool,
    readFileTool,
    applyPatchTool,
    ...discoveryTools,
    ...subagentTools,
]

const TOOL_MAP: ReadonlyMap<string, RegisteredTool> = new Map(
    REGISTERED_TOOLS.flatMap((tool) => tool.names.map((name) => [name, tool] as const)),
)

/** 按工具名查找具体实现；未注册的工具统一回退到通用兜底实现。 */
export function getRegisteredTool(name?: string): RegisteredTool {
    if (!name) return genericTool
    return TOOL_MAP.get(name) ?? genericTool
}

/** 查询工具的布局类型：普通账本（ledger）或独立卡片（standalone）。 */
export function getToolLayout(name?: string): ToolLayout {
    return getRegisteredTool(name).layout
}

/** 一步完成工具边界解析与分派，产出可直接供通用工具面板或审批闸口消费的视图对象。 */
export function resolveToolCall(
    call: ToolCallInput,
    resultView?: ToolResultInput,
    pendingStatus: ToolStatus = 'running',
): ResolvedTool {
    const base = buildToolBaseState(call, resultView, pendingStatus)
    return getRegisteredTool(base.name).resolve(base)
}
