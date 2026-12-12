---
archived: true
archived_to: [code-guardrails]
---

# 类型边界与视图解析：一步解析成判别联合终态，拒绝泛化中间大对象

## 核心根因

代码里反复出现“几十字段扁平大对象 + 泛化中间表示 + 下游满屏运行时 `typeof` 探测”，根因在于**解析边界没有一步完成类型收窄，而是为了偷懒把异构的具体子类和未知扩展兜底硬塞进了同一个扁平结构**。

典型传导链是：入口先把不同形态的数据统一装进一个带 `Record<string, unknown>`、重复文本/对象副本以及各子类专属可选字段的通用中间对象，再按类型名分发给下游专属模块；下游拿到大对象后依然不得不各自手抠字段、做 `typeof` 探测和二次转换——既制造了冗余中间层和空洞命名，又让编译期类型约束彻底失效。

## 正确做法与落地标准

1. **边界一步解析为判别联合（Parse Directly to Target Union）**
   - 凡是已知且有专属逻辑或专属展示形态的异构种类，在唯一解析边界按判别字段直接解析为各自的强类型分支。
   - 下游专属模块只接收自己对应的强类型分支，彻底消灭业务层与视图层散落的 `typeof x === 'string'`、`Array.isArray(...)` 探测与二次解码。
2. **将“开放兜底”隔离在唯一兜底分支内**
   - 若协议允许未来接入未内置的扩展种类，仅在判别联合的独立兜底分支（如通用分支）保留开放结构，并用语义精确的递归 JSON 值/对象类型替代裸 `unknown`。
   - 绝不因为存在少量开放兜底场景，就把所有已知核心种类一起降级成弱类型字典。
3. **按生命周期与变化频率隔离归属**
   - 常驻身份与运行态、可随时清空的按需分页或懒加载缓存应拆成独立子结构或平行映射；仅有唯一调用点的初始化直接就地归位，不套一次性包装函数夹带无关状态。
4. **单遍解码、按需懒格式化**
   - 原始文本载荷在边界只解码一次；仅在复制或文本降级等实际触发瞬间再做序列化格式化，不在渲染热路径的中间对象里同时保存“已解析对象”和“提前格式化的字符串副本”。

## 常见反模式

- **大锅饭中间对象**：把不同子类的互斥专属字段全拍平挂在同一个通用视图对象上，产生大量跨子类无关的可选字段与防御性死兜底分支。
- **半截解码外泄 `unknown`**：解码辅助函数只做了 `JSON.parse` 就把 `unknown` 返回出去，迫使所有调用方各自再套对象守卫和格式化包装函数。
- **泛化收纳袋命名**：用空洞后缀掩盖多职责混杂，让大平层结构不断膨胀且无法一眼辨明字段归属。

## 正反案例对照

### 案例 1：工具展示解析一步收敛为判别联合，并仅在触发时懒格式化

**[BAD] 扁平泛化中间对象 + 提前重复格式化 + 下游满屏 `typeof` 探测与二次解析**

```ts
// 入口把所有工具硬塞进同一扁平大对象，同时存对象副本和提前序列化的字符串副本
export type ToolPresentation = {
    name: string
    label: string
    summary: string
    input: Record<string, unknown>
    decodedInput: { value: unknown; rawText?: string }
    result: Record<string, unknown>
    content: string // 渲染热路径上提前 JSON.stringify(contentRecord, null, 2)
    contentRecord?: Record<string, unknown>
    status: ToolStatus
    exitCode?: number
    nextOffset?: number
}

// 下游分发只能按字符串名判断，各专属视图组件仍要手抠弱类型字典并二次解析
if (name === 'apply_patch') return <FileChanges tool={tool} />

function FileChanges({ tool }: { tool: ToolPresentation }) {
    const files = patchFiles(tool.input, tool.result) // 视图层再次解析补丁原文
    const hasResultFiles = Array.isArray(tool.result.files)
    const showError = typeof tool.result.error === 'string' || typeof tool.result.message === 'string'
    // ...
}

function StartSubagentCard({ tool }: { tool: ToolPresentation }) {
    const childId = typeof tool.result.agentId === 'string' ? tool.result.agentId : ''
    const errorMessage = typeof tool.result.error === 'string' ? tool.result.error : tool.content
    // ...
}
```

**[GOOD] 边界一步解析为按 `kind` 判别的强类型联合，开放结构仅隔离在 `generic` 分支**

```ts
export type JsonPrimitive = string | number | boolean | null
export type JsonValue = JsonPrimitive | JsonValue[] | { [key: string]: JsonValue }
export type JsonObject = { [key: string]: JsonValue }

export type GenericToolOutput =
    | { kind: 'empty' }
    | { kind: 'text'; text: string }
    | { kind: 'json'; value: JsonObject }

export type ApplyPatchToolPresentation = ToolCallBase & {
    kind: 'apply_patch'
    patchText: string
    rawInput: string
    files: PatchFile[]
    applied: boolean
    resultMessage?: string
    fallbackOutput: GenericToolOutput
}

export type StartSubagentToolPresentation = ToolCallBase & {
    kind: 'start_subagent'
    task: string
    definitionId: string
    allowedTools: string[]
    childId: string
    requestedName: string
}

export type GenericToolPresentation = ToolCallBase & {
    kind: 'generic'
    hasInput: boolean
    inputFields: JsonObject
    rawInput: string // 不在渲染热路径提前 JSON.stringify，复制/降级时再调 formatRawJsonText
    output: GenericToolOutput
}

export type ToolPresentation =
    | BashToolPresentation
    | ReadFileToolPresentation
    | ApplyPatchToolPresentation
    | HandoffToolPresentation
    | GenericToolPresentation

// 视图层按 kind 穷尽窄化，专属组件零 typeof 探测、零二次解析
switch (tool.kind) {
    case 'apply_patch':
        return <FileChanges tool={tool} />
    case 'start_subagent':
        return <StartSubagentCard tool={tool} />
    case 'generic':
        return <GenericToolActivity tool={tool} />
}

function FileChanges({ tool }: { tool: ApplyPatchToolPresentation }) {
    const files = tool.files
    const showOutput = Boolean(tool.error) || Boolean(tool.resultMessage) || (!tool.applied && tool.fallbackOutput.kind !== 'empty')
    // ...
}
```

### 案例 2：按生命周期拆分常驻运行态与可驱逐分页缓存，消除伪造默认包装壳

**[BAD] 把常驻身份、可清空历史与降级统计揉进一个 `AgentEntry`，靠伪造 `unknown` 壳补洞**

```ts
export type AgentEntry = {
    agent: AgentView
    entries: HistoryMessage[]
    requests: RequestActivities
    archivedUsage?: UsageTotals // 释放正文后才回退的补偿字段
    page?: { hasMore: boolean; nextCursor?: number }
    loading: boolean
    error: string
}

// 伪造带 state: 'unknown' 的空壳对象，把未加载历史和常驻身份耦合在一起
function historyAgent(sessionId: string, agentId: string): AgentEntry {
    return {
        agent: { ID: agentId, SessionID: sessionId, Kind: 'subagent', name: '子代理', state: 'unknown' },
        entries: [],
        requests: new Map(),
        loading: false,
        error: '',
    }
}

// 切走子代理释放缓存时不得不手工清空大对象里的半数字段
function clearHistory(entry: AgentEntry): AgentEntry {
    const archivedUsage = entry.requests.size > 0 ? summarizeRequestsUsage(entry.requests) : entry.archivedUsage
    return { ...entry, entries: [], requests: new Map(), archivedUsage, page: undefined, error: '', loading: false }
}
```

**[GOOD] 常驻名册与可驱逐历史缓存拆成平行映射，初始化按真实快照就地构建**

```ts
export type SessionAgent = {
    id: string
    sessionId: string
    role: AgentRole
    name: string
    definitionId: string
    run: AgentRunState
    stats: AgentStats
}

export type AgentHistory = {
    entries: HistoryEntry[]
    loaded: boolean
    hasMore: boolean
    nextCursor: number | null
    loading: boolean
    error: AppError | null
}

export type SessionData = {
    agentsById: Record<string, SessionAgent>       // 常驻身份、运行态与累计统计
    historyByAgentId: Record<string, AgentHistory> // 按需懒加载、切走即可整条删除的分页缓存
    // ...
}

// 驱逐非活跃子代理历史：直接删除缓存条目，不碰 agentsById 与统计数据
function evictInactiveSubagentHistory(data: SessionData, agentId: string): Record<string, AgentHistory> {
    const agent = data.agentsById[agentId]
    if (!agent || agent.role !== 'subagent' || agent.run.activeRunId) return data.historyByAgentId
    return deleteRecordEntry(data.historyByAgentId, agentId)
}
```

### 案例 3：解码边界直接收窄结构化 JSON 类型，不外泄 `unknown`

**[BAD] 解析辅助函数返回 `unknown`，导致下游层层强转与重复判空**

```ts
function parseStructuredJSON(content: string): unknown | undefined {
    try {
        const parsed = JSON.parse(content.trim()) as unknown
        return typeof parsed === 'object' && parsed !== null ? parsed : undefined
    } catch {
        return undefined
    }
}

function StructuredResult({ value }: { value: unknown }) {
    if (Array.isArray(value)) {
        return value.map((item) =>
            typeof item === 'object' && item !== null
                ? <StructuredObject record={item as Record<string, unknown>} />
                : <code>{String(item)}</code>
        )
    }
    return <StructuredObject record={value as Record<string, unknown>} />
}
```

**[GOOD] 边界直接返回强类型 `StructuredJSON`，下游消费零 `as` 断言**

```ts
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
        return value.map((item) =>
            isJsonObject(item)
                ? <StructuredObject fields={item} />
                : <code>{Array.isArray(item) ? formatJsonValue(item) : String(item)}</code>
        )
    }
    return <StructuredObject fields={value} />
}
```
