---
id: contract-history-jsonl
layer: contract
access: read-only
covers: [REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-COLLAB-03]
depends: [contract-error-protocol]
read_when: 任意生产、读取、压缩、崩溃恢复或离线分析 v:2 JSONL 对话与定时任务轨迹时必读。
---

# 可分析对话轨迹（JSONL `v:2`）契约规范

## 1. 适用边界与不变量

### 1.1 物理目录布局

轨迹文件与 SQLite 运行元数据彻底解耦，统一存于当前实例数据目录 `<DataRoot>/transcripts/`（默认 `~/.praxis/transcripts/`）：

```text
<DataRoot>/
├── praxis.db                                           # SQLite 运行态元数据（绝不存正文）
├── transcripts/
│   ├── c2c/
│   │   └── seg-0001.jsonl                              # 私聊伴侣房间按 /new 切分的对话段
│   ├── rooms/
│   │   └── <roomId>/
│   │       └── seg-0001.jsonl                          # 群聊房间完整时间线（含被动旁听消息与本 Agent 回复）
│   └── jobs/
│       └── <scheduleId>/
│           └── <YYYY-MM-DDTHH-MM-SS>_<runId>.jsonl     # 隔离定时任务独立追踪（用 scheduleId 避开中文/斜杠路径）
└── logs/
    └── corrupt/
        └── <scope>-<ts>.tail                           # 崩溃残留不完整尾行备份（不污染数据根目录）
```

### 1.2 核心不变量

1. **人类可读与 `jq` 直接可分析**：单行紧凑 UTF-8 JSON + `\n`，编码启用 `SetEscapeHTML(false)` 保留干净中文与代码符号，顶级扁平分析字段（`seq`, `kind`, `at`, `runId`, `agentId`, `speaker`, `origin`, `model`, `latencyMs`, `ttftMs`, `tokens`）支持单行 `jq` 统计 TTFT、缓存命中率（`cacheRead/in`）、工具失败率与群聊可读对话还原。
2. **单调递增逻辑 `seq` 寻址**：每个段文件内从 `seq: 0`（首行 `meta`）起严格单调递增（`0, 1, 2, ...`）。上下文压缩检查点、预算锚点与消息引用一律使用逻辑 `seq`，彻底解耦于底层文件字节偏移。
3. **向前兼容解码**：读取入口校验主版本号 `v == 2` 与核心必填字段，**宽容忽略未知扩展字段**，防止未来新增分析字段触发误报 `storage.corrupted`。
4. **单协程所有权与零 FD 泄漏**：每个活跃房间至多持有 **1 个**打开的 `*os.File` 句柄（由 `Room` 单协程独占写，无写锁竞争），执行 `/new`、房间空闲驱逐或关闭时立即刷盘并关闭；隔离定时任务在 `defer` 立即关闭。
5. **模型上下文与审计追踪严格分层**：只有 `msg`（含 `origin: "group_observe"` 旁听消息）与 `compact` 参与 LLM 上下文重建；`trace` 与 `run_end` 仅供优化分析、统计与崩溃恢复边界判定，绝不喂给模型。

---

## 2. 5 种记录类型（`v:2` Schema）

每行公共头字段：`seq`（`int64`，从 0 递增）、`kind`（5 选 1）、`at`（UTC RFC3339Nano 字符串）。

### 2.1 `meta`（固定 `seq: 0`，首行唯一）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `seq` | `0` | 是 | 固定为 `0` |
| `kind` | `"meta"` | 是 | 文件头标识 |
| `v` | `2` | 是 | Schema 主版本号，当前固定 `2` |
| `at` | `string` | 是 | 段创建时间 |
| `room` | `string` | 是 | 房间 ID（如 `"c2c-main"`、`"room_dev"`）或 `"job:<scheduleId>"` |
| `roomKind` | `string` | 是 | `"c2c"` / `"group"` / `"job"` |
| `segment` | `int` | 否 | 对话段号（`c2c`/`group` 必填，`>= 1`） |
| `workDir` | `string` | 否 | 段创建时的初始工作目录 |
| `scheduleId` | `string` | 否 | 仅 `job` 携带：定时任务 ID |
| `scheduleName` | `string` | 否 | 仅 `job` 携带：人类可读任务名称 |

### 2.2 `msg`（对话、群旁听与工具交互事实，参与 LLM 重放）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `seq`, `kind`, `at` | 见上 | 是 | `kind == "msg"` |
| `runId` | `string` | 否 | 所属运行 ID（被动旁听消息 `group_observe` 不关联 `runId`） |
| `turn` | `int` | 否 | 本次运行内 ReAct 回合序号（从 1 起） |
| `role` | `string` | 是 | `"user"` / `"assistant"` / `"tool"` |
| `agentId` | `string` | 否 | 发言或执行工具的 Agent ID（`assistant`/`tool` 必填，房间主回复固定 `"primary"`） |
| `speaker` | `string` | 否 | 展示名（如 `"主人"`、`"阿策 (@arch_bot)"`、`"小码"`，用于群聊上下文归属与离线阅读） |
| `origin` | `string` | 否 | `"user"`（默认触发输入） / `"group_observe"`（群聊未点名或超跳数消息的被动旁听记录） / `"proactive"`（主动关怀触发） / `"job_summary"`（定时任务单行交接） |
| `model` | `string` | 否 | 仅 `assistant`：`"provider/model"` |
| `reasoningLevel` | `string` | 否 | 仅 `assistant`：推理档位 |
| `stopReason` | `string` | 否 | 仅 `assistant`：`"completed"` / `"tool_calls"` / `"max_tokens"` 等 |
| `latencyMs` | `int64` | 否 | 仅 `assistant`：本次模型响应总耗时（毫秒） |
| `ttftMs` | `int64` | 否 | 仅 `assistant`：首字响应耗时（毫秒） |
| `tokens` | `Usage` | 否 | 仅 `assistant`：扁平用量 `{"in":*int64,"out":*int64,"cacheRead":*int64,"cacheWrite":*int64,"reasoning":*int64}`（省略未上报分项，保留 `&0` 与 `nil` 语义区分） |
| `skills` | `string[]` | 否 | 仅 `assistant`/`tool`：本次加载的技能名称列表，便于统计技能使用频次 |
| `blocks` | `ContentBlock[]` | 是 | 至少 1 项有序内容块 |
| `reasoningState` | `ReasoningState` | 否 | 可选不透明协议续传载荷 `{provider, protocol, model, payload}`，仅同源续传 |

**`ContentBlock` 结构（4 种 `type`）**：
- `{"type":"text","text":"..."}`：人类、同伴机器人或本助手正文；
- `{"type":"thinking","text":"..."}`：展示与分析用思考过程（含 `reasoning_content`），不回传模型；
- `{"type":"tool_call","id":"...","name":"...","input":"<json>"}`：工具调用声明；
- `{"type":"tool_result","id":"...","name":"...","text":"...","ok":true,"err":{...},"ms":12,"spilledPath":"..."}`：工具回执；同轮全部工具回执按声明顺序打包进单条 `role: "tool"` 原子写入。

### 2.3 `compact`（基于 `seq` 的上下文压缩检查点）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `seq`, `kind`, `at` | 见上 | 是 | `kind == "compact"` |
| `trigger` | `string` | 是 | `"auto"` / `"manual"` |
| `agentId` | `string` | 否 | 触发或执行本次压缩的 Agent ID |
| `compactedThroughSeq` | `int64` | 是 | 已摘要收拢的最大 `seq`（含） |
| `retainedSeqs` | `int64[]` | 否 | 摘要后原样保留的最近完整运行边界内 `seq` 列表（绝不拆分任何 `assistant(tool_call)` 与 `tool` 回执） |
| `beforeTokens` | `int` | 是 | 压缩前估算 Token 数 |
| `afterTokens` | `int` | 是 | 压缩后估算 Token 数（必须严格小于 `beforeTokens` 才允许提交） |
| `flushedMemory` | `bool` | 是 | 压缩前是否成功执行了静默记忆提炼回调 |
| `model` | `string` | 否 | 执行摘要的模型 `"provider/model"` |
| `latencyMs` | `int64` | 否 | 摘要模型调用总耗时 |
| `tokens` | `Usage` | 否 | 摘要模型调用用量 |
| `summary` | `string` | 是 | 结构化摘要正文（群聊房间必须采用中立第三人称归属表述，清晰标明发言者，禁止第一人称混淆） |

### 2.4 `trace`（提示词优化与审计追踪，**模型重放跳过**）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `seq`, `kind`, `at` | 见上 | 是 | `kind == "trace"` |
| `runId` | `string` | 否 | 关联运行 ID |
| `agentId` | `string` | 否 | 关联 Agent ID |
| `event` | `string` | 是 | `"approval"` / `"retry"` / `"skill_loaded"` / `"subrun"` |
| `data` | `map[string]any` | 是 | 受控脱敏结构化字段（如 approval 的 `verdict`/`decision`/`waitMs`、retry 的 `attempt`/`httpStatus`/`backoffMs`、skill_loaded 的 `name`、subrun 的 `targetAgent`/`turns`/`latencyMs`/`ok`） |

### 2.5 `run_end`（运行结算与崩溃恢复边界）

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `seq`, `kind`, `at` | 见上 | 是 | `kind == "run_end"` |
| `runId` | `string` | 是 | 本次运行 ID |
| `agentId` | `string` | 是 | 本次运行负责 Agent ID |
| `outcome` | `string` | 是 | `"completed"` / `"interrupted"` / `"failed"` |
| `turns` | `int` | 是 | 本次运行迭代轮数 |
| `toolCalls` | `int` | 是 | 本次运行工具调用总次数 |
| `latencyMs` | `int64` | 是 | 本次运行总耗时（毫秒） |
| `tokens` | `Usage` | 否 | 本次运行跨全部尝试/摘要/审核汇总用量 |
| `err` | `ErrorSummary` | 否 | 仅 `failed` / `interrupted` 携带脱敏错误摘要 |

---

## 3. 写入、恢复与活跃窗口读取规则

- **写入与回滚**：追加单行或批次（`AppendBatchAndSync`）前记录文件起始偏移；若 `Write` 或 `Sync` 失败，立即 `Truncate(start)` 回滚至写入前长度；若回滚失败则标记句柄受损并拒绝后续写入。
- **强制 `fsync` 边界**：`meta` + 首条消息、每条触发运行的用户输入 `msg(user)`、被动旁听 `msg(origin="group_observe")`、`compact`、`run_end`、主动关怀原子批次 `[msg(proactive), msg(assistant), run_end]`、定时交接批次 `[msg(job_summary), run_end]` 与崩溃补写批次必须 `Sync()` 后返回。
- **打开与崩溃恢复（O(1) 尾检 + 单趟前扫）**：
  1. 校验普通文件（拒绝符号链接）；空文件待首条写入时创建。
  2. O(1) 检查末字节是否为 `\n`：若非 `\n`，定位最后一个 `\n`，将残缺尾行拷贝至 `<DataRoot>/logs/corrupt/<scope>-<ts>.tail` 并 `Sync`，再 `Truncate` 原文件并 `Sync`。
  3. 单趟顺序前扫（`bufio.Reader.ReadBytes('\n')`）：校验首行 `meta` 且 `v == 2`（主版本不兼容返回 `ErrStorage(incompatible_version)`，完整行 JSON 损坏返回 `ErrStorage(corrupted)`，原文件保持不动），构建 `nextSeq`、由最近 `compact` + `retainedSeqs` + 后续 `msg` 组成的活跃窗口、全段累计统计以及尾段未闭合状态。
  4. 若末尾存在未配 `run_end` 的挂起运行（纯 `group_observe` 消息无 `runId`，不视作挂起运行），检查最后一条 `msg`：若为带 `tool_call` 的 `assistant` 且缺少对应 `role: "tool"`，先生成合成中断 `msg(tool)`（每块带 `ErrExecution(interrupted)`），再与 `run_end(outcome: "interrupted")` 经一次 `AppendBatchAndSync` 原子闭合。全过程零模型与工具调用。

---

## 4. 最小合法样例

```json
{"seq":0,"kind":"meta","v":2,"at":"2026-12-20T01:00:00.000Z","room":"room_dev","roomKind":"group","segment":1,"workDir":"/repo"}
{"seq":1,"kind":"msg","at":"2026-12-20T01:00:01.000Z","role":"user","speaker":"Alice (@alice)","origin":"group_observe","blocks":[{"type":"text","text":"@arch_bot 评审一下缓存方案"}]}
{"seq":2,"kind":"msg","at":"2026-12-20T01:00:03.200Z","role":"user","speaker":"阿策 (@arch_bot)","origin":"user","runId":"run_01","blocks":[{"type":"text","text":"建议按房间隔离前缀缓存，补充一下代码落地细节。"}]}
{"seq":3,"kind":"msg","at":"2026-12-20T01:00:04.500Z","runId":"run_01","turn":1,"role":"assistant","agentId":"primary","speaker":"小码","model":"anthropic/claude-sonnet","stopReason":"completed","latencyMs":1280,"ttftMs":310,"tokens":{"in":860,"out":92,"cacheRead":640},"blocks":[{"type":"text","text":"可以在 context.Budget 中按 shapeKey 锚定 seq，改动集中在 internal/context/budget.go。"}]}
{"seq":4,"kind":"run_end","at":"2026-12-20T01:00:04.505Z","runId":"run_01","agentId":"primary","outcome":"completed","turns":1,"toolCalls":0,"latencyMs":1305,"tokens":{"in":860,"out":92,"cacheRead":640}}
{"seq":5,"kind":"compact","at":"2026-12-20T02:00:00.000Z","trigger":"auto","agentId":"primary","compactedThroughSeq":4,"retainedSeqs":[],"beforeTokens":92000,"afterTokens":4100,"flushedMemory":true,"model":"deepseek/deepseek-chat","latencyMs":1820,"tokens":{"in":88000,"out":610},"summary":"Alice 发起缓存方案评审；阿策建议按房间隔离前缀缓存，小码给出了基于 context.Budget 锚定 seq 的代码落点。"}
```
