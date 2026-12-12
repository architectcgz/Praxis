---
archived: true
archived_to: [code-guardrails]
---

# 接口组合与数据构造：拒绝模糊的解包透传，显式声明字段归属

## 核心思考方式

跨模块、跨层或跨组合单元传递数据时，**第一要务是让阅读者在调用点一眼看清每个字段与参数的来源和归属，而不是少敲几行键**。

一旦在返回值、DTO 构造或通用调用入口里使用 `...` 整包展开透传，接口契约就会从“显式声明”退化为“隐式拼盘”：阅读者被迫顺着多层调用链反查上游定义，且同名字段静默覆盖、多余内部字段泄漏等问题往往在编译期悄无声息地被放行。

## 落地拆分 / 判断标准

1. **组合层返回值（Hook / Facade / Controller 聚合）**
   - 优先按职责领域返回**结构化子对象**（例如将底层数据、领域状态、输入控制分别挂载为具名子属性），或逐字段显式列出对外契约。
   - 严禁把子单元的整个返回对象用 `...subResult` 直接拍平混入父级返回值，更禁止形成多层嵌套的链式解包。
2. **外部边界与 DTO 构造（RPC / API 桥接与数据映射）**
   - 协议调用入口使用显式具名参数或显式参数数组，避免用宽泛的可变参数 `...args` 掩盖真实入参个数与位置契约。
   - DTO 转换与规范化必须逐字段显式构造目标结构，确保新增、删改或重命名字段时类型系统与代码审阅都能直接感知。
3. **状态与集合的不可变更新**
   - 小结构或固定字段对象的局部更新优先逐字段显式构造；数组复制、排序与追加优先使用语义直白的标准方法（如复制构造函数、拼接、切片）。
   - 仅在大型同类型状态快照只需修改极少字段时，收敛到单一、受控的局部补丁辅助函数内处理，杜绝在业务分支中到处散落多层嵌套展开。

## 常见反模式

- **隐式字段遮蔽（Silent Shadowing）**：在返回 `{ ...base, clearError }` 等展开结构时，外层同名属性悄然覆盖内层字段，调用方难以区分两者的语义差异与真实生效版本。
- **跨层透传雪球**：底层模块被中层用 `...` 整包吸收，中层再被顶层用 `...` 整包吸收，最终视图层消费的庞大对象毫无边界感，难以追踪字段归属与清理死代码。
- **宽泛透传掩盖契约漂移**：用 `...raw` 包装外部响应或用 `...args` 转发桥接调用，把未声明字段或错位参数带入内部可信区，破坏边界隔离。

## 正反案例对照

### 案例 1：组合 Hook 与组件 Props 拒绝整包拍平与静默遮蔽

**[BAD] 链式 `...` 拍平返回值、同名属性静默覆盖与 Props 盲转发**

```ts
// 顶层工作区 Hook：commands 覆盖 data 同名字段，外层 error/clearError 再次静默遮蔽内层属性
export function useProjectWorkspace() {
    // ...
    return { ...data, ...commands, error: commands.error || data.error, clearError }
}

// 单会话页面 Hook：把整个 agents 对象拍平混入页面返回值
export function useSessionPage(options: SessionPageOptions) {
    // ...
    return {
        ...agents,
        sessionLoading: data.sessionLoading,
        busy: submission.busy || commands.busy,
        error,
        clearError,
    }
}

// 视图组件：用 ...options 盲转发剩余属性，调用点无法看出参数流向
export function SessionWorkspace({ active, onStateChange, ...options }: Props) {
    const page = useSessionPage(options)
    // ...
}
```

**[GOOD] 按职责领域挂载具名子对象，逐字段显式声明对外契约与传参**

```ts
export function useProjectWorkspace() {
    // ...
    return {
        data,
        openSessionIds,
        activeSessionId,
        createNewSession,
        renameSession,
        deleteSession,
        busy: sessionCommands.busy,
        errorMessage,
        clearError,
    }
}

export function useSessionPage(options: SessionPageOptions) {
    // ...
    return {
        store,
        agent,
        taskInput,
        sessionLoading: sessionData.loading,
        sessionError: sessionData.error,
        busy: runSubmission.submitting || commands.busy || sessionData.closing,
        status,
        bannerError,
        clearError,
        submitInput,
        stopMain,
        stopSubagent,
    }
}

export function SessionWorkspace({
    sessionID,
    projectID,
    title,
    catalog,
    active,
    disabled,
    createNewSession,
    onStateChange,
}: SessionWorkspaceProps) {
    const page = useSessionPage({ sessionID, projectID, title, catalog, disabled, createNewSession })
    // ...
}
```

### 案例 2：API 边界 DTO 规范化必须逐字段显式构造

**[BAD] 用 `...raw` / `...value` 盲拷贝透传外部响应与解析产物**

```ts
export function parseToolApproval(value: RawToolApproval): ToolApproval {
    return { ...value, ...parseToolCallInput(value.name, value.arguments) }
}

export async function selectSession(sessionID: string): Promise<SessionSnapshot> {
    const raw = await getSessionBinding().SelectSession(sessionID)
    return {
        ...raw,
        pendingApprovals: (raw.pendingApprovals ?? []).map(parseToolApproval),
    }
}
```

**[GOOD] 边界逐字段显式映射，契约变更由类型系统即时捕获**

```ts
export function openSession(sessionId: string): CancellablePromise<OpenedSession> {
    return callBinding(() => SessionBindings.OpenSession(sessionId)).then((opened) => ({
        session: opened.session,
        primaryAgentId: opened.primaryAgentId,
        agents: opened.agents ?? [],
        primaryHistory: {
            entries: opened.primaryHistory?.entries ?? [],
            hasMore: Boolean(opened.primaryHistory?.hasMore),
            nextCursor: opened.primaryHistory?.nextCursor ?? null,
        },
        approval: opened.approval,
        pendingApprovals: opened.pendingApprovals ?? [],
    }))
}
```

### 案例 3：状态与字典更新收敛到受控单点原语，消除多层嵌套展开

**[BAD] 在业务分支中遍地散落多层嵌套对象展开与集合展开**

```ts
data = { ...data, endedRuns: new Set([...data.endedRuns, runId]) }

data = { ...data, session: { ...data.session, title: event.data.title, updatedAt: event.data.updatedAt } }

data = { ...data, byId: { ...data.byId, [id]: { ...entry, agent: { ...entry.agent, state } } } }
```

**[GOOD] 小对象显式全字段构造，大快照与字典收敛为单一受控局部更新原语**

```ts
// 小型固定结构：逐字段显式构造
export function withSessionTitle(session: Session, title: string, updatedAt?: string): Session {
    return {
        id: session.id,
        projectId: session.projectId,
        title,
        state: session.state,
        approvalMode: session.approvalMode,
        createdAt: session.createdAt,
        updatedAt: updatedAt ?? session.updatedAt,
    }
}

// 大型同类型快照与字典：收敛到单一受控补丁原语
export function patchSessionData(data: SessionData, patch: Partial<SessionData>): SessionData {
    return Object.assign({}, data, patch)
}

export function setRecordEntry<T>(record: Record<string, T>, key: string, value: T): Record<string, T> {
    const next: Record<string, T> = Object.assign({}, record)
    next[key] = value
    return next
}

// 业务调用点语义清晰、零嵌套展开噪音
const endedRuns = new Set(data.endedRuns)
endedRuns.add(runId)
data = patchSessionData(data, {
    endedRuns,
    session: withSessionTitle(data.session, title, updatedAt),
    agentsById: setRecordEntry(data.agentsById, agentId, nextAgent),
})
```
