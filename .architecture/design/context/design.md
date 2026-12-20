---
id: design-context
layer: module
access: read-only
covers: [REQ-EXEC-04, REQ-COLLAB-01, REQ-MEM-01]
depends: [contract-history-jsonl, contract-error-protocol, design-core, design-provider, design-modelcall]
read_when: 修改多 Agent 分视角上下文投影 BuildForAgent、连续 user 消息合并、O(1) seq 预算锚点、消息边界压缩或预压缩记忆提炼时读取。
---

# 多视角上下文与压缩（`context`）设计

## 1. 职责与非职责

- **负责**：
  - 提供多 Agent 视角投影器 `BuildForAgent`：把共享房间轨迹中的 `compact` 与活跃 `msg` 投影为指定 `agentID` 的合法模型消息序列，并自动合并相邻 `role: user` 文本消息以兼容严格交替角色要求的模型接口。
  - 提供 O(1) `seq` 锚定上下文预算器 `Budget`：以 `(shapeKey, anchoredSeq, anchoredLen)` 缓存上次实测或估算锚点（`shapeKey` 涵盖系统提示词与排序工具定义哈希，`/reload` 或 MCP 变更时自动失效），消除每轮 O(N) 全量哈希开销。
  - 提供消息边界安全压缩器 `Compressor`：在达到当前发言 Agent 模型窗口阈值（默认 90%）或用户触发 `/compact` 时，先调用非致命 `BeforeCompact` 回调执行预压缩记忆提炼，再严格按完整记录与运行边界切分摘要（群聊强制中立第三人称归属表述），仅在真实缩减上下文体积时提交 `compact` 检查点。
- **不负责**：
  - 不直接读写磁盘 JSONL 或 SQLite（由 `engine` 传入内存窗口并落盘返回的 `compact` 记录）。
  - 不直接操作 `memory.Store` 底层文件（预压缩记忆提炼通过 `engine` 注入的 `BeforeCompact` 回调在对应 `ScopedView` 内执行）。

## 2. 对外接口

### 构造与装配依赖

- `NewBudget() *Budget`：每个 `Room` 持有独立无锁预算追踪器（由 `Room` 单协程使用）。
- `NewCompressor(client modelcall.Client, beforeCompact BeforeCompactFunc) *Compressor`
  - 注入依赖：`modelcall.Client`（执行摘要模型请求）、`BeforeCompactFunc`（可选预压缩静默记忆提炼回调，30s 超时且失败非致命）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `context` | `BuildForAgent(agentID string, records []core.TranscriptRecord) ModelContext` | 将 `compact` + 活跃 `msg` 投影为指定 `agentID` 的模型消息序列，合并连续 `user` 文本并跳过其他 Agent 内部工具杂讯 |
| `Budget` | `Evaluate(input BudgetInput) BudgetReport` | O(1) 结合 `(shapeKey, anchoredSeq)` 与新增记录估算总 Token，判断是否需要触发自动压缩或已超必留上限 |
| `Budget` | `Anchor(shapeKey string, lastSeq int64, actualInputTokens int)` | 在模型返回实测输入用量后推进 O(1) 锚点 |
| `Compressor` | `Compress(ctx context.Context, req CompressRequest) (CompressResult, error)` | 执行 `BeforeCompact` 提炼、按运行边界选定 `retainedSeqs`、调用摘要模型并校验 `afterTokens < beforeTokens` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/provider`（`Message`、`EstimateTextTokens`）、`backend/internal/modelcall`（`Client`、`Retry`）。
- 遵守的共享契约：`contract-history-jsonl`（消费 `compact`/`msg` 并产出新 `compact`）、`contract-error-protocol`（必留超限返回 `ErrExecution(resource_limit)`）。

## 4. 核心数据结构与状态不变量

- **`BuildForAgent` 多 Agent 视角投影不变量**：
  1. 若存在最新 `compact`，先注入一条前缀标注为历史参考资料的 `role: user` 摘要消息；
  2. `msg.AgentID == agentID` 且 `role` 为 `assistant` 或 `tool`：按自身原生角色回放（保留同源 `reasoningState` 与完整工具交互对，过滤 `thinking` 块）；
  3. 人类消息（`role == "user"`）与**其他 Agent 的公开文本回复**（`role == "assistant"` 且 `AgentID != agentID`）：全部投影为 `role: user`，格式为 `[SpeakerName]: <text>`；自动跳过其他 Agent 仅包含工具调用或空文本的中间回合，剥离其 `thinking` 与 `reasoningState`；
  4. **连续 `role: user` 强制合并**：将紧邻的多条 `role: user` 文本消息以 `\n\n` 合并为单条 `user` 消息，从根源杜绝严格 Anthropic 及国产中转站（DeepSeek/Qwen/Moonshot）因连续 `user` 报 HTTP 400。
- **跨 Agent 完整运行边界不变量**：`Compressor` 计算 `retainedSeqs` 时只允许在**全体 Agent 均无未闭合 `tool_call` 的完整运行边界**切分，绝不把任意 Agent 的 `assistant(tool_call)` 与其 `role: tool` 拆开。
- **防无效循环压缩不变量**：若压缩后估算 `afterTokens >= beforeTokens` 或可压缩前段为空，则 `Committed = false` 并记录 `lastAttemptedSeq`，在有新进展前不再反复浪费调用摘要模型；若必留窗口自身超出模型窗口则返回 `ErrExecution(resource_limit)`。
- **系统提示词前缀缓存布局不变量**：顺序固定为 `[静态前缀：AGENT.md + 按名排序的技能目录 + 房间成员花名册] -> [动态尾块：当前作用域记忆 + 当前时间 + 当前工作目录]`，确保动态信息永不破坏静态前缀的 Prompt Cache。

## 5. 关键流程与并发/异常边界

- **压缩主流程**：
  1. `Budget.Evaluate` 基于当前发言 Agent 的模型窗口判定触发自动压缩（或主人手动 `/compact`）；
  2. 调用 `BeforeCompact(flushCtx, snapshot)`（限 30s 超时、单回合仅记忆工具、严格绑定房间 `ScopedView`，失败只记日志不阻断压缩）；
  3. 仅按消息/记录整条边界切分待压缩段（禁止在 JSON 字符串中间按字节或符文截断），群聊场景指示摘要模型产出**中立第三人称归属摘要**（如“主人提出…，阿策建议…”）；
  4. 校验 `afterTokens < beforeTokens` 后返回完整 `compact` 记录供 `Room` 同步落盘并重置 `Budget` 锚点。
- **并发与锁边界**：`BuildForAgent` 与 `Compressor` 均无共享可变状态；`Budget` 归属单个 `Room` 协程独占无锁。
- **失败与取消边界**：摘要模型失败按 `modelcall.Retry` 退避重试，仍失败或被 `/stop` 取消时不破坏原有活跃轨迹；`BeforeCompact` 超时或异常时将 `flushedMemory` 置为 `false` 并继续完成压缩。

## 6. 代码落点

- 根路径：`backend/internal/context/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`BuildForAgent` 合并连续 `user` 轮次）**：多 Agent 群聊天然会产生人类与多位同伴连续发言的场景，在上下文投影层统一合并既让所有 Agent 看清完整发言归属，又兼容全部严格对话角色校验的国内外模型接口。
- **取舍 2（异构模型群聊以当前发言 Agent 窗口触发压缩）**：群里可能混用 128k 与 32k 模型，由当前发言 Agent 窗口触发压缩并以第三人称中立摘要共享，保证房间内所有成员始终基于同一合法精简窗口协作。
- **取舍 3（`(shapeKey, anchoredSeq)` O(1) 增量锚定估算）**：依托 `v:2` JSONL 单调递增 `seq` 的只追加性质，以系统提示词与工具定义哈希加最后实测序号实现 O(1) 预算判定，避免长对话反复全量重算。
