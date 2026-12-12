---
stage: logic
scope: universal
triggers:
  - 为按需懒加载、首屏请求、分页拉取或实时尾部增量合并建模状态
  - 同时维护 loading/loaded/error/items 多个平铺布尔字段或伪造 EMPTY_* 占位态
rule: 区分未加载、首屏加载、失败和已就绪；增量不冒充完整快照，加载窗口内的事件必须有明确去向。
---

# 异步与分页阶段状态机（替代平铺布尔标志）

## 根本错因

把 `loaded`、`loading`、`error`、`entries`、`hasMore`、`nextCursor` 平铺在同一个扁平对象里并配全空常量 `EMPTY_*`，会在类型层面放行大量现实中不可能成立的非法状态组合（如 `loading: true` 与 `error` 并存、`loaded: false` 却带数据或游标），迫使消费端处处手写极易漏项的 `loading && !loaded` 表达式；更危险的是，实时推送增量会在尚未完成首屏拉取时基于空壳硬设 `loaded: true`，永久截断前文历史与分页能力。

## 适用边界

这里只判断数据状态转移与事件衔接。订阅建立、清理与过期请求隔离归[响应式生命周期](./reactive-effect-lifecycle.md)。缓存存放位置不决定数据是否已就绪。

## 审查要点

- **明确初态**：单对象可用显式 `idle`；按键惰性缓存可用缺失键表示未加载或已驱逐。不要让空列表同时表示未加载与已加载无结果。
- 用互斥阶段判别联合/和类型表达生命周期：`loading` / `error` / `ready`（含数据列表、分页游标与局部翻页态），彻底消除 `loaded` 布尔标志。
- **封闭状态转移入口**：暴露领域语义明确的转移方法（如 `beginLoad`、`mergePage`、`failLoad`），严禁对外暴露允许自由拼装布尔字段的宽泛补丁 setter（如 `setState({ loading?, error? })`）。
- **核对快照和事件的交接点**：快照截到 100 → 加载中收到 101 → 快照返回。逐步指出谁保留或补回 101、如何按稳定标识去重和排序。检查加载失败、重试和驱逐后是否仍可恢复。不能规定所有系统都缓存或都忽略事件。

## 正反例对照

### 例 1：阶段判别联合 + 缺省代表未加载 + 封闭转移入口

**[BAD] 平铺布尔标志与 `EMPTY_*` 空壳，消费端满屏易漏组合判断且补丁接口放行非法态**

```ts
type HistoryState = {
    entries: Entry[]
    loaded: boolean
    hasMore: boolean
    nextCursor: number | null
    loading: boolean
    error: AppError | null
}
const EMPTY_HISTORY: HistoryState = { entries: [], loaded: false, hasMore: false, nextCursor: null, loading: false, error: null }

const needsInit = (h?: HistoryState) => !h || (!h.loaded && !h.loading && !h.error)

function renderPanel(history: HistoryState) {
    if (history.loading && !history.loaded) return renderLoading() // 漏写 !loaded 会把翻页刷成整页重载
    if (history.error && !history.loaded) return renderError(history.error)
    return renderList(history)
}
store.patchHistory(id, { loading: true, error: someErr }) // 宽泛补丁放行非法组合
```

**[GOOD] 缺省代表未加载，判别联合收窄阶段，转移方法按当前 `status` 封闭迁移**

```ts
type ReadyHistory = {
    status: 'ready'
    entries: Entry[]
    hasMore: boolean
    nextCursor: number | null
    loadingEarlier: boolean
    earlierError: AppError | null
}
type HistoryState = { status: 'loading' } | { status: 'error'; error: AppError } | ReadyHistory

const needsInit = (h?: HistoryState) => h === undefined

function beginLoad(cur: HistoryState | undefined): HistoryState {
    return cur?.status === 'ready'
        ? Object.assign({}, cur, { loadingEarlier: true, earlierError: null })
        : { status: 'loading' }
}

function renderPanel(history?: HistoryState) {
    if (!history || history.status === 'loading') return renderLoading()
    if (history.status === 'error') return renderError(history.error)
    return renderList(history) // 下游只消费已窄化的 ReadyHistory
}
```

### 例 2：只有可重放时才跳过加载期推送，不能用增量冒充首屏

**[BAD] 未拉首屏收到尾部增量，基于 `EMPTY_*` 硬设 `loaded: true` 永久丢前文与游标**

```ts
function onAppended(map: Record<string, HistoryState>, id: string, appended: Entry[]) {
    const base = map[id] ?? EMPTY_HISTORY
    return setRecord(map, id, Object.assign({}, base, { entries: mergeByOffset(base.entries, appended), loaded: true }))
}
```

**[GOOD] 已核实可重放时，未就绪阶段不直接更新视图**

前提：快照含一致的游标；调用方安装快照后从该游标重放并无缝接续订阅，失败重试不会提前确认未处理事件。下例只展示视图合并，不负责重放；`mergeByOffset` 按稳定偏移去重排序。

```ts
function onAppended(map: Partial<Record<string, HistoryState>>, id: string, appended: Entry[]) {
    const cur = map[id]
    if (cur?.status !== 'ready') return map
    return setRecord(map, id, Object.assign({}, cur, { entries: mergeByOffset(cur.entries, appended) }))
}
```

**[EXCEPTION]** 一次性推送且不能补拉时，直接 `return map` 会丢失 101。若能在取快照前订阅，先按目标和加载代次暂存事件，安装快照时合并、去重并转入实时处理。若连交接点或去重依据都没有，先确认协议，不承诺无损。
