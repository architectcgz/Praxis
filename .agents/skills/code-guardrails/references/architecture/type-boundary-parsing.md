---
stage: architecture
scope: universal
triggers:
  - 解析异构 JSON/事件/块数据、构造视图模型或组合常驻态与按需缓存结构
  - 在解析辅助函数或结构体内保留宽泛 unknown/any 字典迫使下游反复二次断言
rule: 已知类型信息应随数据保留到消费点，不让下游重新猜测类型或为不同生命周期伪造占位对象。
---

# 类型边界一步解析与生命周期数据拆分

## 根本错因

解析边界为偷懒把异构种类和开放兜底全塞进同一个带弱类型字典（如 `Record<string, unknown>` / `map[string]any`）的扁平大对象，或让解析辅助函数把未收窄的 `unknown`/`any` 直接外泄出去，会让编译期类型约束失效，迫使下游各消费点散落运行时类型探测、强转断言与二次解码，并在热路径重复保存提前格式化的字符串副本；把常驻身份/运行态与可驱逐懒加载缓存揉在同一对象里，则会逼出伪造的空壳对象与手工清空半数字段的补丁代码。

## 适用边界

这里只判断数据形态和类型信息是否保留。入口由谁校验见[校验归属](./validation-boundaries.md)，缓存中的合法状态转移见[异步状态](../logic/async-state-machine.md)。判别联合、平行映射是可选表达，不是跨语言的固定实现。

## 审查要点

- **边界一步解析为强类型判别联合（和类型）**：已知且有专属逻辑或展示形态的异构种类，在唯一解析边界按判别字段一步收窄为各自强类型分支，消除下游散落的运行时类型探测、强转断言与二次解析。
- **开放兜底隔离在唯一分支**：协议允许未知扩展种类时，仅在独立兜底分支（如 `generic`）保留开放结构，并用精确的递归结构化 JSON 值/对象类型替代裸 `unknown`/`any`。
- **按生命周期拆分常驻态与可驱逐缓存**：常驻身份/运行态与可随时清空的按需分页缓存拆成平行映射（驱逐时直接整条删除），不塞进同一大对象靠伪造 `unknown` 空壳补洞。
- **单遍解码、按需懒格式化**：原始文本载荷在边界只解码一次；复制或文本降级所需格式化字符串仅在触发瞬间计算，不在渲染热路径中间对象同时保存解析对象与预格式化字符串副本。

## 正反例对照

### 例 1：唯一边界按 `kind` 一步收窄为判别联合，开放兜底隔离在 `generic`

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

**[GOOD] 边界一步解析成强类型联合，专属消费端零类型探测、零二次解析且按需懒格式化**

```ts
type JsonPrimitive = string | number | boolean | null
type JsonValue = JsonPrimitive | JsonValue[] | { [key: string]: JsonValue }
type JsonObject = { [key: string]: JsonValue }

type PatchActivity = ActivityBase & { kind: 'apply_patch'; files: PatchFile[]; applied: boolean; rawInput: string }
type GenericActivity = ActivityBase & { kind: 'generic'; inputFields: JsonObject; rawInput: string; output: GenericOutput }
type ActivityView = PatchActivity | CommandActivity | GenericActivity

function renderActivity(item: ActivityView) {
    switch (item.kind) {
        case 'apply_patch': return renderPatch(item) // 只接收 PatchActivity，零 typeof 探测
        case 'generic': return renderGeneric(item)   // 仅在复制/降级时懒格式化 rawInput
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
