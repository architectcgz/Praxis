---
id: design-context
layer: module
access: read-only
covers: [REQ-EXEC-04, REQ-COLLAB-01, REQ-MEM-01]
depends: [contract-history-jsonl, contract-error-protocol, design-core, design-platform]
read_when: 修改上下文投影 BuildForAgent、连续 user/旁听消息合并、O(1) seq 预算锚点、消息边界压缩或预压缩记忆提炼时读取。
---

# 上下文投影与压缩（`context`）设计

## 1. 职责与非职责

- **负责**：
  - 提供上下文投影器 `BuildForAgent`：把房间轨迹中的 `compact` 与活跃 `msg`（含群聊被动旁听 `OriginGroupObserve` 与触发消息）投影为指定 `agentID` 的合法模型消息序列，保留发言者署名并自动合并相邻 `role: user` 文本消息以兼容严格交替角色要求的模型接口。
  - 提供 O(1) `seq` 锚定上下文预算器 `Budget`：以 `(shapeKey, anchoredSeq, anchoredLen)` 缓存上次实测或估算锚点（`shapeKey` 涵盖系统提示词与排序工具定义哈希，`/reload` 或 MCP 变更时自动失效），消除每轮 O(N) 全量哈希开销。
  - 提供消息边界安全压缩器 `Compressor`：在达到当前模型窗口阈值（默认 90%）或用户触发 `/compact` 时，先调用非致命 `BeforeCompact` 回调执行预压缩记忆提炼，再严格按完整记录与运行边界切分摘要（群聊强制中立第三人称归属表述），仅在真实缩减上下文体积时提交 `compact` 检查点。
- **不负责**：
  - 不直接读写磁盘 JSONL 或 SQLite（由 `engine` 传入内存窗口并落盘返回的 `compact` 记录）。
  - 不直接操作 `memory.Store` 底层文件（预压缩记忆提炼通过 `engine` 注入的 `BeforeCompact` 回调在对应 `ScopedView` 内执行）。

## 2. 对外接口

### 构造与装配依赖

- `NewBudget() *Budget`：每个单次运行持有独立无锁预算追踪器（由单协程顺序访问）。
- `NewCompressor(beforeCompact BeforeCompactFunc) *Compressor`
  - 注入依赖：`BeforeCompactFunc`（可选预压缩静默记忆提炼回调，30s 超时且失败非致命）；摘要调用 `SummaryFunc` 在调用 `Compress` / `Compact` 时按次传入。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `context` | `BuildForAgent(agentID string, records []core.TranscriptRecord) ModelContext` | 将 `compact` + 活跃 `msg`（含 `group_observe`）投影为指定 `agentID` 的模型消息序列，合并连续 `user` 文本 |
| `ModelContext` | `Append(rec core.TranscriptRecord)` | 增量追加单条新记录到已投影的模型消息窗口，维持连续 `user` 合并与角色规范 |
| `Budget` | `Check(model core.ModelSpec, sysPrompt string, tools []core.ToolDefinition, records []core.TranscriptRecord) (BudgetCheck, error)` | O(1) 结合 `(shapeKey, anchoredSeq, anchoredLen)` 与新增记录估算总 Token，判断是否需触发自动压缩或已超必留上限 |
| `Budget` | `Observe(shape [sha256.Size]byte, records []core.TranscriptRecord, actualInputTokens int)` | 在模型返回实测输入用量后推进 O(1) 锚点；非正数时清空旧锚点 |
| `Budget` | `Reset()` | 清空前缀锚点缓存（压缩落盘或重置上下文后调用） |
| `Compressor` | `Compress(ctx context.Context, rawRecords []core.TranscriptRecord, opts CompressOptions, requestSummary SummaryFunc) (CompressResult, error)` | 预算触发自动压缩：执行 `BeforeCompact` 提炼、按完整运行边界挑选保留尾部、调用摘要模型并校验体积缩减 |
| `Compressor` | `Compact(ctx context.Context, rawRecords []core.TranscriptRecord, opts CompactOptions, requestSummary SummaryFunc) (CompactResult, error)` | 手动 `/compact` 压缩：支持可选 `Focus`，将全部活跃记录压缩为单条无保留尾部的摘要检查点 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、Go 标准库（摘要模型调用通过回调注入，包内自带中英文 Token 估算，不依赖 `provider` 或 `modelcall`）。
- 遵守的共享契约：`contract-history-jsonl`（消费 `compact`/`msg` 并产出新 `compact`）、`contract-error-protocol`（必留超限返回 `ErrExecution(resource_limit)`）。

## 4. 核心数据结构与状态不变量

- **`BuildForAgent` 视角投影不变量**：
  1. 若存在最新 `compact`，先注入一条前缀标注为历史参考资料的 `role: user` 摘要消息；
  2. `msg.AgentID == agentID` 且 `role` 为 `assistant` 或 `tool`：按自身原生角色回放（保留同源 `reasoningState` 与完整工具交互对，过滤 `thinking` 块）；
  3. 人类消息、群聊被动旁听消息（`OriginGroupObserve`，来自群内人类或同伴机器人）及其他来源文本：投影为 `role: user`，群聊场景携带 `[SpeakerName]: <text>` 署名；
  4. **连续 `role: user` 强制合并**：群聊中被动旁听会自然累积多条连续 `user` 记录，投影器将紧邻的多条 `role: user` 文本以 `\n\n` 合并为单条 `user` 消息，从根源杜绝严格 Anthropic 及国产中转站（DeepSeek/Qwen/Moonshot）因连续 `user` 报 HTTP 400。
- **完整运行边界不变量**：`Compressor` 计算 `retainedSeqs` 时只允许在无未闭合 `tool_call` 的完整运行边界切分，绝不把 `assistant(tool_call)` 与其 `role: tool` 拆开。
- **防无效循环压缩不变量**：若压缩后估算 `afterTokens >= beforeTokens` 或可压缩前段为空，则 `Committed = false` 并记录 `lastAttemptedSeq`，在有新进展前不再反复浪费调用摘要模型；若必留窗口自身超出模型窗口则返回 `ErrExecution(resource_limit)`。
- **系统提示词前缀缓存布局不变量**：顺序固定为 `[静态前缀：AGENT.md + 按名排序的技能目录] -> [动态尾块：当前作用域记忆 + 当前时间 + 当前工作目录 + 群聊身份与协作提示]`，确保动态信息永不破坏静态前缀的 Prompt Cache。

## 5. 关键流程与并发/异常边界

- **压缩主流程**：
  1. `Budget.Check` 基于当前模型窗口判定触发自动压缩（或主人手动 `/compact` 调用 `Compressor.Compact`）；
  2. 调用 `BeforeCompact(flushCtx, snapshot)`（限 30s 超时、单回合仅记忆工具、严格绑定房间 `ScopedView`，失败只记日志不阻断压缩）；
  3. 仅按消息/记录整条边界切分待压缩段（禁止在 JSON 字符串中间按字节或符文截断），群聊场景指示摘要模型产出**中立第三人称归属摘要**（清晰标明每位人类与同伴机器人发言者）；
  4. 校验 `afterTokens < beforeTokens` 后返回完整 `compact` 记录供 `Room` 同步落盘并重置 `Budget` 锚点。
- **并发与锁边界**：`BuildForAgent` 与 `Compressor` 均无共享可变状态；`Budget` 归属单个 `Room` 协程独占无锁。
- **失败与取消边界**：摘要模型失败按 `modelcall.Retry` 退避重试，仍失败或被 `/stop` 取消时不破坏原有活跃轨迹；`BeforeCompact` 超时或异常时将 `flushedMemory` 置为 `false` 并继续完成压缩。

## 6. 代码落点

- 根路径：`backend/internal/context/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`BuildForAgent` 合并连续 `user` 与 `group_observe` 轮次）**：多进程群聊被动旁听会连续写入多条他人发言，在上下文投影层统一带署名合并既让 Agent 看清完整群聊经过，又兼容全部严格角色交替校验的国内外模型接口。
- **取舍 2（`(shapeKey, anchoredSeq)` O(1) 增量锚定估算）**：依托 `v:2` JSONL 单调递增 `seq` 的只追加性质，以系统提示词与工具定义哈希加最后实测序号实现 O(1) 预算判定，避免长对话与高频旁听反复全量重算。
