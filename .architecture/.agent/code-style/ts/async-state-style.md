# TypeScript 异步状态与生命周期规范

前端运行在单线程事件循环上，没有多线程锁竞争；真正的工程风险集中在**异步状态混乱、慢请求覆盖新选择、多入口重复提交、以及副作用与组件生命周期清理失控**。本规范保持极简务实，拒绝过度封装。

---

## 1. 清晰的异步状态建模

### 1.1 标准加载使用最简 4 态

单次或首屏异步加载统一显式区分 **`idle | loading | ready | error`**，杜绝把空数组 `[]` 同时当作“还没加载”“加载失败”和“确实为空”：

```ts
export type AsyncState<T> =
    | { status: 'idle' }
    | { status: 'loading' }
    | { status: 'ready'; data: T }
    | { status: 'error'; error: AppError }
```

### 1.2 已有数据后的刷新/翻页不卸载当前视图

当页面已经有已加载数据时，刷新或加载更多**不得把主状态退回 `'loading'`**（否则会卸载当前页面和用户输入）；保留已有数据，用简单的局部标志（如 `loadingMore` / `refreshing`）和局部错误提示表达。

### 1.3 异步操作错误自带目标归属，不用 `useEffect` 清错

写操作或局部动作的错误反馈直接携带操作目标 ID，渲染时只展示属于当前目标的错误；切换目标自动失效，无需用被动 `useEffect` 手动清空：

```ts
const [actionError, setActionError] = useState<{ targetId: string; error: AppError } | null>(null)

// 渲染时按归属过滤，切页瞬间不会闪现旧目标的错误
const visibleError = actionError?.targetId === currentId ? actionError.error : null
```

---

## 2. 防过期响应覆盖（同步换代次 + `AbortController`）

### 2.1 在用户动作入口同步换代

切页、切换选中项或输入搜索条件时，必须在**事件处理器当下同步递增代次并中止上一笔请求**，严禁延迟到 `useEffect` 里换代：

```ts
const generationRef = useRef(0)
const abortRef = useRef<AbortController | null>(null)

async function selectItem(id: string) {
    const gen = ++generationRef.current
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller

    setState({ status: 'loading' })
    try {
        const data = await fetchItem(id, { signal: controller.signal })
        if (gen !== generationRef.current || controller.signal.aborted) return
        setState({ status: 'ready', data })
    } catch (err) {
        if (gen !== generationRef.current || controller.signal.aborted) return
        setState({ status: 'error', error: normalizeError(err) })
    }
}
```

### 2.2 并发查询与实时推送合并，不粗暴整批覆盖

- 发起多路并发查询（如 `Promise.all`）时，由外层统一代次决定结果是否发布；
- 查询期间如果已通过实时事件收到更新的数据（如更新后的标题或状态），落盘查询结果时按实体保留更新值，避免把界面回滚到旧快照；
- 释放某项缓存或销毁对应视图时，立即令该项在途分页请求代次失效。

---

## 3. 多入口防重复提交（轻量防重入）

React 的 `setState` 是异步批处理的，单靠按钮 `disabled={pending}` 挡不住极短时间内的双击，也挡不住不同视图对同一资源的重复触发。

- **在资源所有者处用轻量 `inFlight` 集合同步拦截**：进入 `await` 前同步标记，在 `finally` 中移除；
- 业务上只有“必须依次执行”的少数顺序写操作才做串行排队，绝大多数提交直接忽略重入即可。

```ts
const inFlight = useRef(new Set<string>())

async function submitOnce(targetId: string, run: () => Promise<void>): Promise<void> {
    if (inFlight.current.has(targetId)) return
    inFlight.current.add(targetId)
    try {
        await run()
    } finally {
        inFlight.current.delete(targetId)
    }
}
```

---

## 4. `useEffect` 边界与组件生命周期清理

1. **`useEffect` 只对接外部系统**：订阅、DOM 事件监听、定时器、`ResizeObserver`、`matchMedia` 等放在 Effect 中，且必须完整 cleanup，确保在 React Strict Mode 双重 setup/cleanup 下行为一致。
2. **禁止被动 `useEffect` 善后**：不要用 Effect 去清空旧错误、更新请求代次、关闭失效菜单，或把同源字段从目录反写回详情；这些都应在触发动作当下同步完成，或直接从单一数据源派生。
3. **保活隐藏页的三重门控**：当非活动标签/页面保持挂载隐藏时，全局键盘事件、快捷键和定时器必须同时满足 **可见态 + 无模态弹窗遮挡 + `!event.defaultPrevented`**：

```ts
useEffect(() => {
    if (!isVisible || modalOpen) return
    const onKeyDown = (event: KeyboardEvent) => {
        if (event.defaultPrevented) return
        if (event.key === 'Escape') {
            event.preventDefault()
            onClose()
        }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
}, [isVisible, modalOpen, onClose])
```

4. **不可见不工作，失败即止步**：静态展示项不创建 `setInterval`；浮层定位判定空间不足并关闭后，立即中止后续焦点移动和监听注册；同类共享事件通道只在最外层订阅一次再向各消费者分发。

---

## 5. 编码与评审自检清单

- [ ] 加载态是否明确区分 `idle / loading / ready / error`，没有拿空数组 `[]` 兼当加载中或加载失败？
- [ ] 已有数据时的刷新或翻页是否保留当前页面，没有把主状态退回 `'loading'` 导致界面卸载？
- [ ] 切换目标的请求代次是否在事件入口同步更新，并在异步返回后核对代次或 `AbortSignal`？
- [ ] 多入口共享的写操作是否在所有者层有同步 `inFlight` 防重入拦截，不单靠异步 `disabled`？
- [ ] 是否消除了用被动 `useEffect` 清错误、换代次或反写同源数据的写法？
- [ ] 保活隐藏页的全局监听、快捷键和定时器是否受可见态、模态态与 `defaultPrevented` 门控并完整清理？
