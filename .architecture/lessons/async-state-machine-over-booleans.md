---
archived: true
archived_to: [code-guardrails]
---

# 异步与分页状态建模：用阶段状态机替代平铺布尔标志，让非法状态不可表示

## 核心思考方式

处理按需懒加载、首屏请求与分页增量并存的异步数据时，最容易滋生隐蔽缺陷的做法，是把 `loaded`、`loading`、`error`、`entries`、`hasMore`、`nextCursor` 全部平铺在同一个扁平对象里，再配一个全空默认值常量（如 `EMPTY_STATE`）。

这种建模方式在类型上放行了大量现实中不可能成立的组合（例如 `loaded: false` 却带有 `entries`、`loading: true` 与 `error` 同时存在、`loaded: false` 却携带翻页游标），迫使每个读取点反复手写 `loading && !loaded`、`error && !loaded`、`loaded && hasMore && !loading` 这类脆弱的布尔表达式；更危险的是，实时推送事件很容易在对象尚未完成首屏加载时从空壳起步并顺手将 `loaded` 错置为 `true`，永久截断前文历史与分页能力。

第一性原则是：**让非法状态在类型层面不可表示**。用互斥的生命周期阶段判别联合表达状态机，用映射表缺省（`undefined`）代表“未加载”，只在真正进入 `ready` 阶段后才承载数据列表与翻页子状态，从而彻底消除 `loaded` 布尔标志与假空壳默认值。

## 落地拆分 / 判断标准

1. **按真实生命周期阶段拆分判别联合，消除 `loaded` 布尔标志**
   - 容器映射中的缺省值（`undefined`）唯一代表“尚未加载或缓存已驱逐”，不为未加载对象伪造 `EMPTY_*` 占位实例。
   - 明确区分首屏阶段与就绪后的翻页阶段：
     - `{ status: 'loading' }`：首屏加载中（外层展示整区加载态）；
     - `{ status: 'error'; error: AppError }`：首屏加载失败（外层展示整区错误与重试）；
     - `{ status: 'ready'; entries; hasMore; nextCursor; loadingEarlier; earlierError }`：首屏已就绪（即使 `entries` 为空也明确属于“已加载且真实为空”，后续翻页的加载与报错只在局部呈现、不销毁已有内容）。
   - 判别“是否需要触发首次懒加载”直接退化为 `history === undefined`，清晰无歧义。
2. **封闭状态转移入口，拒绝宽泛的布尔补丁 setter**
   - 不对外暴露 `setState({ loading?, error? })` 这类允许调用方自由拼装布尔字段的接口，改为领域语义明确的封闭转移方法（如 `beginLoad`、`mergePage`、`failLoad`）。
   - 转移方法内部按当前 `status` 决定迁移路径：未就绪时在 `undefined / error -> loading -> ready | error` 之间迁移；已就绪时只在 `ready` 内更新 `loadingEarlier` 与 `earlierError`，从根源上杜绝非法字段组合。
3. **实时增量与下游视图只消费窄化后的就绪终态**
   - 实时追加事件（如服务端流式落盘通知）只代表“尾部新增记录”，并不等价于“已完成首屏拉取与分页游标初始化”，因此仅在 `current?.status === 'ready'` 时原地合入，绝不在未加载态下伪造 `ready`。
   - 内容展示子组件直接要求接收窄化后的 `ReadyHistory` 类型，由外层壳统一处理 `undefined` / `loading` / `error`，消除下游组件中层层重复的防御性判空。

## 常见反模式

- **布尔标志组合爆炸**：平铺 `loaded`、`loading`、`error` 三个标志，导致每个页面和 Hook 都要手写多条件逻辑与（`loading && !loaded && entries.length === 0`），漏写一个否定条件就会把翻页刷新渲染成整页白屏重载。
- **伪造 `EMPTY_*` 占位空壳**：用 `map[id] ?? EMPTY_STATE` 抹平“从未加载”与“已加载但真实 0 条记录”的差异，既容易让空数据集陷入重复拉取死循环，也诱使写入路径把空壳当合法初值继续叠加字段。
- **实时增量越权标记加载完成**：在未完成首屏分页的情况下收到尾部增量事件，直接基于空壳追加条目并硬设 `loaded: true`，导致后续用户点开视图时跳过首屏拉取，既丢前文又丢失 `hasMore` 与游标。
- **宽泛局部补丁暴露半残状态**：提供通用 `patchState({ loading, error })` 给调用方拼装，容易在异常分支忘记复位 `loading` 或在重试分支忘记清空 `error`。

## 正反案例对照

### 案例 1：用阶段判别联合替代平铺布尔标志与空壳默认值

**[BAD] 平铺 `loaded` / `loading` / `error` 与 `EMPTY_HISTORY`，消费端满屏布尔组合判断**

```ts
type AgentHistory = {
    entries: HistoryEntry[]
    loaded: boolean
    hasMore: boolean
    nextCursor: number | null
    loading: boolean
    error: AppError | null
}

const EMPTY_HISTORY: AgentHistory = {
    entries: [],
    loaded: false,
    hasMore: false,
    nextCursor: null,
    loading: false,
    error: null,
}

// 必须同时拼三个否定条件才能区分“未加载”和“已加载为空 / 失败 / 加载中”
function needsInitialLoad(history: AgentHistory | undefined): boolean {
    return !history || (!history.loaded && !history.loading && !history.error)
}

// 视图层处处区分首屏态与翻页态，极易漏写 !loaded
function SubagentDetail({ history }: { history: AgentHistory }) {
    if (history.loading && !history.loaded) return <LoadingView />
    if (history.error && !history.loaded) return <ErrorView error={history.error} />
    return <Conversation history={history} />
}

// 宽泛补丁接口允许拼出 loading: true 与 error 非空并存等非法状态
store.setHistoryState(agentId, { loading: true, error: null })
```

**[GOOD] 缺省代表未加载，用阶段判别联合收窄状态与转移入口，彻底移除 `loaded`**

```ts
type ReadyAgentHistory = {
    status: 'ready'
    entries: HistoryEntry[]
    hasMore: boolean
    nextCursor: number | null
    loadingEarlier: boolean
    earlierError: AppError | null
}

type AgentHistory =
    | { status: 'loading' }
    | { status: 'error'; error: AppError }
    | ReadyAgentHistory

// 未加载就是 undefined，不再伪造 EMPTY_* 占位对象
function needsInitialLoad(history: AgentHistory | undefined): boolean {
    return history === undefined
}

function canLoadEarlier(history: AgentHistory | undefined): boolean {
    return Boolean(history?.status === 'ready' && history.hasMore && history.nextCursor !== null && !history.loadingEarlier)
}

// 封闭转移方法按阶段收敛迁移，杜绝非法状态组合
function beginHistoryLoad(current: AgentHistory | undefined): AgentHistory {
    return current?.status === 'ready'
        ? Object.assign({}, current, { loadingEarlier: true, earlierError: null })
        : { status: 'loading' }
}

function failHistoryLoad(current: AgentHistory | undefined, error: AppError): AgentHistory {
    return current?.status === 'ready'
        ? Object.assign({}, current, { loadingEarlier: false, earlierError: error })
        : { status: 'error', error }
}

// 外层按 status 穷尽收窄，内容组件只接收已就绪的 ReadyAgentHistory
function SubagentDetail({ history }: { history?: AgentHistory }) {
    if (!history || history.status === 'loading') return <LoadingView />
    if (history.status === 'error') return <ErrorView error={history.error} />
    return <Conversation history={history} />
}
```

### 案例 2：实时增量只合入 `ready` 状态，杜绝未加载态被误标为首屏完成

**[BAD] 未拉首屏时收到实时增量，基于空壳强行写 `loaded: true` 截断前文历史**

```ts
function applyHistoryAppended(data: SessionData, agentId: string, appended: HistoryEntry[]): SessionData {
    const base = data.historyByAgentId[agentId] ?? EMPTY_HISTORY
    // 即使之前从未拉过首屏，也硬设 loaded: true 且保留 hasMore: false，
    // 导致用户点开详情时跳过首屏拉取，前文与分页游标永久丢失
    const next: AgentHistory = Object.assign({}, base, {
        entries: mergeByOffset(base.entries, appended),
        loaded: true,
    })
    return setHistory(data, agentId, next)
}
```

**[GOOD] 实时增量仅在 `status === 'ready'` 时合并，未加载态留待按需首屏分页拉全**

```ts
function applyHistoryAppended(data: SessionData, agentId: string, appended: HistoryEntry[]): SessionData {
    const current = data.historyByAgentId[agentId]
    if (current?.status !== 'ready') {
        // 尚未加载首屏时保持 undefined / loading / error，不伪造残缺历史
        return data
    }
    const next: ReadyAgentHistory = Object.assign({}, current, {
        entries: mergeByOffset(current.entries, appended),
    })
    return setHistory(data, agentId, next)
}
```
