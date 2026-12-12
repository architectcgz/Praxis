---
stage: architecture
scope: universal
triggers:
  - 解析异构 JSON/事件/块数据、建模互斥业务结果或阶段依赖字段、组合常驻态与按需缓存
  - 保留宽泛 unknown/any 字典、用并列布尔表示互斥状态、封闭联合缺穷尽消费，或多入口重复维护同一投影规则
rule: 已知类型与互斥状态应在边界一次收窄并用类型系统表达，封闭分支保持穷尽且同一概念共用单一投影来源。
---

# 类型边界一步解析、合法状态建模与生命周期拆分

## 根本错因

三类类型建模与边界解析捷径会让编译期保证失效并引发下游漂移：
1. **宽泛弱类型大对象与外泄 `unknown`/`any`**：把异构种类和开放兜底全塞进带 `Record<string, unknown>` / `map[string]any` 的扁平对象，迫使下游散落运行时类型探测、强转断言、二次解码与热路径预格式化副本；
2. **并列布尔允许非法状态且消费端缺穷尽检查**：在普通业务结果（如审批裁决、任务结算）中用多个并列布尔与松散可选字段（如同时允许 `approved: true` 且 `denied: true`，或拒绝时缺失必要原因）表达互斥状态，或在消费封闭判别联合时遗漏分支导致静默降级；
3. **生命周期混杂与多入口重复投影**：把常驻身份/运行态与可驱逐懒加载缓存揉在同一对象里逼出 `unknown` 空壳补洞，或把同一业务概念在历史加载、实时流、重连恢复等入口各写一套投影逻辑，修改一处即产生漂移。

## 适用边界

这里只判断数据形态、互斥状态表达、类型信息保留与单一投影归属。入口由谁校验见[校验归属](./validation-boundaries.md)，加载/分页/增量的异步状态转移见[异步状态](../logic/async-state-machine.md)。判别联合、受控构造、平行映射均按目标语言惯用法表达，不强行在 Go 中模拟 TS 联合类型。

## 审查要点

- **边界一步解析为强类型判别联合（和类型）**：已知且有专属逻辑或展示形态的异构种类，在唯一解析边界按判别字段一步收窄为各自强类型分支，消除下游散落的运行时类型探测、强转断言与二次解析。
- **互斥业务状态与阶段字段收窄（让非法状态无法表达）**：审批结果、执行终态、阶段性载荷等互斥结果，优先用判别联合（TS）或状态枚举 + 受控构造器（Go）绑定各状态专属字段，避免并列布尔允许矛盾组合。
- **封闭类型穷尽消费，开放协议隔离兜底**：消费封闭判别联合或枚举时保持穷尽覆盖（如 TS `Record<Code, ...>` 映射表或 `never` 穷尽分支），防止新增种类被静默漏掉；协议允许未知扩展时，仅在唯一独立兜底分支（如 `generic`）保留精确递归 JSON 值类型。
- **同一业务概念保持单一投影来源**：历史加载、实时事件与重连恢复等入口需将同一领域模型转为同一视图时，复用单一投影函数，避免多份相似代码各自演化产生漂移。
- **按生命周期拆分常驻态与可驱逐缓存**：常驻身份/运行态与可随时清空的按需分页缓存拆成平行映射（驱逐时直接整条删除），不塞进同一大对象靠伪造 `unknown` 空壳补洞。
- **单遍解码、按需懒格式化**：原始文本载荷在边界只解码一次；复制或文本降级所需格式化字符串仅在触发瞬间计算，不在渲染热路径中间对象同时保存解析对象与预格式化字符串副本。

## 正反例对照

### 例 1：唯一边界按 `kind` 一步收窄为判别联合，封闭分支穷尽消费，开放兜底隔离在 `generic`

**[BAD] 扁平泛化中间大对象 + 热路径预序列化副本 + 下游满屏类型探测与二次解析**

```ts
type ActivityView = {
    name: string
    input: Record<string, unknown>
    result: Record<string, unknown>
    content: string // 渲染热路径提前 JSON.stringify(result, null, 2)
    exitCode?: number
}

function FileChanges({ item }: { item: ActivityView }) {
    const files = parsePatch(item.input, item.result) // 视图层二次解析原文
    const hasErr = typeof item.result.error === 'string' // 下游手抠弱类型字典
}
```

**[GOOD] 边界一步解析成强类型联合并穷尽消费，专属分支零类型探测、零二次解析且按需懒格式化**

```ts
type JsonPrimitive = string | number | boolean | null
type JsonValue = JsonPrimitive | JsonValue[] | { [key: string]: JsonValue }
type JsonObject = { [key: string]: JsonValue }

type PatchActivity = ActivityBase & { kind: 'apply_patch'; files: PatchFile[]; applied: boolean; rawInput: string }
type CommandActivity = ActivityBase & { kind: 'command'; command: string; exitCode?: number }
type GenericActivity = ActivityBase & { kind: 'generic'; inputFields: JsonObject; rawInput: string; output: GenericOutput }
type ActivityView = PatchActivity | CommandActivity | GenericActivity

function renderActivity(item: ActivityView) {
    switch (item.kind) {
        case 'apply_patch': return renderPatch(item)     // 只接收 PatchActivity，零 typeof 探测
        case 'command': return renderCommand(item)       // 完整覆盖封闭联合的每个已知分支
        case 'generic': return renderGeneric(item)       // 仅在复制/降级时懒格式化 rawInput
        default: {
            const exhaustive: never = item
            return exhaustive
        }
    }
}
```

### 例 2：常驻态与可驱逐缓存拆为平行映射，解码边界直接收窄结构化类型

**[BAD] 常驻态与可清空历史混在同一条目靠伪造 `unknown` 壳补洞；解码辅助外泄 `unknown`**

```ts
type ItemEntry = { meta: ItemMeta; records: RecordItem[]; loading: boolean; error: string }
const fakeEntry = (id: string): ItemEntry => ({ meta: { id, state: 'unknown' }, records: [], loading: false, error: '' })

function parseStructuredJSON(raw: string): unknown | undefined { /* ... */ }
// 下游被迫手写 (item as Record<string, unknown>) 强转
```

**[GOOD] 平行映射按生命周期独立驱逐；边界直接返回强类型 `StructuredJSON`**

```ts
type StoreState = {
    metaById: Record<string, ItemMeta>            // 常驻身份、运行态与统计
    recordsById: Record<string, PagedRecords>     // 按需懒加载，驱逐直接 delete 整条
}

type StructuredJSON = JsonObject | JsonValue[]
function parseStructuredJSON(raw: string): StructuredJSON | undefined {
    try {
        const parsed = JSON.parse(raw.trim()) as JsonValue
        return Array.isArray(parsed) || isJsonObject(parsed) ? parsed : undefined
    } catch {
        return undefined
    }
}
```

### 例 3：编码时已知块类型，不从输出反解标记

**[BAD]** 已在 `ToolResultBlock` 分支构造 JSON，又对所有编码结果执行 `json.Unmarshal`，仅为分出工具结果与其他块。

**[GOOD]** 编码成功时把已知类型与载荷一起交给分组逻辑，直接按类型分流。编码失败应返回原错误，不能把空载荷当作有效块。

**[EXCEPTION]** 旧持久化记录若只含不透明载荷、没有可靠类型标记，在读取边界首次解析判别字段是必要操作。

### 例 4：互斥业务结果收窄为判别形态，拒绝并列布尔允许非法状态

**[BAD] 并列布尔允许“同时批准与拒绝”或“拒绝却无原因”，消费方被迫反复组合判空**

```ts
type ApprovalDecision = {
    approved: boolean
    denied: boolean
    reason?: string
}
```

**[GOOD] 用判别联合绑定各状态专属字段，非法组合在编译期即被阻止**

```ts
type ApprovalDecision =
    | { status: 'approved' }
    | { status: 'denied'; reason: string }
```
