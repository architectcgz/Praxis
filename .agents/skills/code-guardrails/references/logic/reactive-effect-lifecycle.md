---
stage: logic
scope: 有渲染与副作用生命周期的声明式 UI，具体 API 以使用中的框架版本为准
triggers:
  - 编写响应式组件渲染、派生状态、副作用 Hook/Effect、定时器或事件订阅
  - 在渲染期触发副作用、遗漏清理函数或存在异步请求乱序回写竞态
rule: 渲染不产生外部副作用；按实际依赖管理订阅和资源，可能乱序完成的请求不能覆盖新目标。
---

# 响应式渲染纯净度与副作用生命周期

## 根本错因

声明式与响应式 UI 中的顽固运行期 Bug 主要源于三类副作用失控：
1. **渲染期掺杂副作用**：在纯视图计算或状态归约器内直接修改外部可变引用、触发订阅或写共享状态，破坏渲染幂等性并在并发/重复渲染下制造脏状态；
2. **副作用依赖与回调身份耦合**：把每次渲染都会换引用的回调函数放进副作用依赖，导致订阅反复重连或定时器不断重置；或反过来漏写业务依赖造成陈旧闭包；
3. **缺少对称清理与过期请求防护**：订阅、原生事件监听、定时器与异步请求缺少对称清理（cleanup / dispose / abort）及代次检查，在卸载、重复挂载或快速切换目标时引发内存泄漏与旧响应覆盖新状态。

## 适用边界

只判断副作用何时开始、失效与释放。没有持有资源的同步操作无需空清理函数；结果归属确定后的分页与事件合并见[异步状态](./async-state-machine.md)。

## 审查要点

- 视图渲染函数与状态归约器（updater / reducer）必须保持纯函数，严禁在渲染期间产生副作用或随意改写可变引用。
- 副作用（订阅、原生监听、定时器）只应依赖真正决定其重建/重计时的业务状态；需要在不重建连接的前提下读取最新回调或最新值时，使用对应框架提供的稳定事件读取原语（而非把不稳定回调塞进依赖数组，也禁止靠漏写依赖制造陈旧闭包）。
- 所有订阅、监听、定时器与异步请求必须具备对称的清理释放逻辑，确保支持重复 setup / cleanup 与组件卸载零残留。
- 异步拉取并发竞态使用请求代次（generation / sequence）或取消令牌拦截过期响应，防止慢请求回写覆盖更新后的视图状态。

## 正反例对照

### 例 1：分离“触发重建的业务依赖”与“最新回调读取”，并做好对称清理与竞态防护

**[BAD] 渲染期直接改写可变引用；不稳定回调放进依赖导致每次重渲染都重置计时器；异步无过期保护**

```ts
function useAutoDismiss(message: string, onDismiss: () => void) {
    // 反模式 1：渲染/计算期直接修改外部可变状态，破坏纯度
    latestRef.current = onDismiss

    // 反模式 2：onDismiss 每次重渲染换引用，导致 3 秒定时器反复被清零重建
    watchEffect([message, onDismiss], () => {
        if (!message) return
        const timer = setTimeout(() => onDismiss(), 3000)
        return () => clearTimeout(timer)
    })
}

async function selectTarget(id: string) {
    const data = await fetchDetail(id) // 反模式 3：快速切换 A->B 时，慢响应 A 会覆盖新状态 B
    state.detail = data
}
```

**[GOOD] 副作用仅依赖业务值、通过稳定事件原语读最新回调并对称清理；异步请求带代次与取消保护**

```ts
function useAutoDismiss(message: string, onDismiss: () => void) {
    const dismissLatest = createStableEvent(onDismiss) // 按所用框架使用稳定事件原语（如 React useEffectEvent）

    watchEffect([message], () => {
        if (!message) return
        const timer = setTimeout(() => dismissLatest(), 3000)
        return () => clearTimeout(timer)
    })
}

let requestSeq = 0
let activeController: AbortController | null = null

async function selectTarget(id: string) {
    activeController?.abort()
    const controller = new AbortController()
    activeController = controller
    const seq = ++requestSeq
    const data = await fetchDetail(id, controller.signal)
    if (seq !== requestSeq || controller.signal.aborted) return // 拦截过期响应
    state.detail = data
}
```
