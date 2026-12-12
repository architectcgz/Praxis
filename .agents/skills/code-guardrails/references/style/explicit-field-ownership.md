---
stage: style
scope: universal
triggers:
  - 在组合层返回值、参数转发、外部 DTO 映射或状态更新中使用整包解包透传（...obj/**kwargs）
  - 调用方穿透其他对象的内部可变结构直接读写集合，绕过所有者业务动作或破坏其不变量
rule: 映射契约时显式声明允许传递的字段，修改外部对象状态必须经由所有者的业务动作，不盲透传也不穿透内部结构。
---

# 显式字段归属、封装边界与受控不可变更新

## 根本错因

两类偷懒写法会悄无声息地破坏字段归属与对象封装：
1. **整包解包盲透传**：在组合层返回值、参数转发或外部 DTO 映射里使用 `...obj` / `**kwargs`，使接口契约从“显式声明”退化为“隐式拼盘”——同名属性静默遮蔽（Silent Shadowing）、多余内部字段泄漏、未声明外部字段进入可信区都会在编译期被静默放行，业务分支里散落多层嵌套展开也会制造严重可读性噪音；
2. **穿透对象所有权（LoD 违背）**：调用方直接越过模块边界钻入其他 Store 或服务的内部索引、数组与可变状态（如 `workspace.agentStore.state.byId[id].messages.push(msg)`），绕开所有者维护的去重、订阅通知与状态转换不变量，使内部数据结构与所有外部调用方紧耦合。

## 适用边界

只判断字段在转换中是否越界/被覆盖，以及调用方是否穿透了其他对象的内部可变所有权。直接消费同一份强类型契约时，不为逐字段赋值重建平行 DTO；若争议是哪个来源有权覆盖配置，先看[校验归属](../architecture/validation-boundaries.md)；参数暴露能力是否过宽归[最小接口](./minimal-interface.md)。

**[EXCEPTION]** 读取只读 DTO、值对象或不可变配置快照的嵌套字段（如 `request.Agent.Model.Name`）不属于穿透所有权，不应按点号数量机械判错，也不应为此制造大量空壳 getter。

## 审查要点

- **组合层返回值显式声明归属**：聚合器 / Facade / 组合 Hook 按职责领域挂载具名子对象或逐字段列出对外契约，严禁 `...subResult` 整包拍平、多层链式解包与同名属性静默遮蔽。
- **参数传递拒绝盲转发**：严禁用 `{ active, ...options }` 或 `**kwargs` 盲转发剩余属性掩盖真实入参流向，改为逐字段显式传递。
- **外部边界与 DTO 逐字段显式构造**：API / 桥接转换必须逐字段映射目标结构，严禁 `...raw` 盲拷贝透传外部响应或用宽泛 `...args` 掩盖真实入参个数与位置契约。
- **禁止穿透内部可变结构（LoD）**：核对调用方是否直接触碰其他对象的内部字典、数组或缓存并自行维护不属于自己的状态不变量；状态变更应通过所有者提供的具名业务动作完成，不暴露裸集合 setter 或原地修改内部字段。
- **受控局部不可变更新**：小对象逐字段显式构造；大型同类型快照与字典局部更新收敛至单一受控原语函数，杜绝业务分支散落多层嵌套展开。

## 正反例对照

### 例 1：组合返回值与参数转发显式声明字段归属，拒绝整包拍平

**[BAD] 链式 `...` 拍平造成同名属性静默遮蔽，参数盲转发掩盖真实依赖**

```ts
export function createWorkspaceController() {
    // commands 覆盖 data 同名字段，外层 error/clearError 再次静默遮蔽内层
    return { ...data, ...commands, error: commands.error || data.error, clearError }
}

export function renderWorkspace({ active, onStateChange, ...options }: Props) {
    const page = initPage(options) // 调用点无法看出透传了哪些字段
}
```

**[GOOD] 按职责挂载具名子对象并逐字段显式声明返回值与传参**

```ts
export function createWorkspaceController() {
    return { data, openIds, activeId, createItem, busy: commands.busy, errorMessage, clearError }
}

export function renderWorkspace({ sessionId, projectId, title, catalog, active, onStateChange }: Props) {
    const page = initPage({ sessionId, projectId, title, catalog })
}
```

### 例 2：外部 DTO 逐字段显式映射 + 大快照更新收敛至单一受控原语

**[BAD] `...raw` 盲透传外部响应字段，业务分支遍地多层嵌套展开**

```ts
const parseApproval = (raw: RawApproval) => ({ ...raw, ...parseInput(raw.name, raw.args) })

data = { ...data, byId: { ...data.byId, [id]: { ...entry, agent: { ...entry.agent, state } } } }
```

**[GOOD] DTO 逐字段显式构造；小对象全字段构造，大快照/字典走受控补丁原语**

```ts
const parseApproval = (raw: RawApproval): ToolApproval => ({
    id: raw.id,
    toolName: raw.name,
    input: parseInput(raw.name, raw.args),
})

const patchData = (cur: StoreState, patch: Partial<StoreState>): StoreState => Object.assign({}, cur, patch)
const setEntry = <T,>(rec: Record<string, T>, key: string, val: T): Record<string, T> => {
    const next: Record<string, T> = Object.assign({}, rec)
    next[key] = val
    return next
}
data = patchData(data, { itemsById: setEntry(data.itemsById, id, withItemState(entry, state)) })
```

### 例 3：经由所有者业务动作修改状态，禁止穿透内部可变集合（LoD）

**[BAD] 调用方穿透 Store 内部结构原地修改数组，绕过通知、去重与状态不变量**

```ts
// 调用方耦合了 Store 的内部索引布局与可变数组，订阅者收不到通知且可能写入重复消息
workspace.agentStore.state.byId[agentId].messages.push(optimisticMessage)
```

**[GOOD] 通过所有者提供的语义动作更新状态，封装内部索引与不变量维护**

```ts
// 所有者统一负责不可变更新、去重、提交确认与订阅广播
agentStore.beginInput(agentId, optimisticMessage)
```
