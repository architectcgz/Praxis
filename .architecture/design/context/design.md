---
id: design-context
layer: module
access: read-only
covers: [REQ-EXEC-04]
depends: [contract-history-jsonl, contract-error-protocol, contract-validation, design-core, design-platform, design-provider, design-hook]
read_when: 开发或修改活跃历史窗口构建与增量演进、前缀缓存与协议对齐 Token 预算检查、以及 90%->10%-20% 自动压缩或超限保护时读取。
---

# 模型上下文与自动压缩（`context`）设计

## 1. 职责与非职责

- **负责**：
  - 提供单次执行前的初始模型上下文构建 `Build`：将 `Session.ReadContextHistory` 返回的历史切片（最近一条 `Summary`、其 `RetainedOffsets` 原文及后续 `Message`）组装为协议中立 `ModelContext`，自动过滤不回传模型的 `thinking` 块与非上下文条目（`ModelRequestError`、`ModelRequestInterrupted`、`RunSummary`）。
  - 提供单次 ReAct 循环内的纯内存上下文演进方法 `ModelContext.Append`、`ModelContext.LoadedTools` 与 `CompressResult.CommitSummaryOffset`：与 `Build` 共用同一套单条目过滤规则，供 `Loop` 在每条新产出落盘拿到物理偏移后增量更新局部 `workingCtx`，不在 `Session` 上常驻缓存历史切片。
  - 提供单次 ReAct 循环局部变量 `Budget`：内置安全余量、请求结构预留与 90% 高水位触发阈值，并维护基于实测 `input_tokens` 与消息前缀散列的锚点缓存，按 `provider` 实际协议编码口径通过 `Check` 判定预算是否充足或需触发压缩，通过 `Observe` 校准实测锚点、通过 `Reset` 清空锚点。
  - 提供无状态压缩器 `Compressor`：内置 10%–20% 目标水位（默认 15%）与摘要长度上限（4096 tokens），持有 `Hooks *hook.Dispatcher`（`BeforeCompression`/`AfterCompression`），在预算不足时通过 `Compress` 完成自动尾定位当前输入、三档阶梯保留（`retainedTail -> inputOnly -> summaryOnly`）与滚动摘要压缩；必留内容超限时返回 `execution_resource_limit`，严禁静默截断用户输入或进入无限压缩循环。
- **不负责**：
  - 不直接操作磁盘文件、JSONL 日志或 `storage`（历史切片与摘要模型调用均通过参数与回调函数注入）。
  - 不发起网络请求或处理上游重试（由调用方将非流式摘要模型请求封装为 `RequestSummaryFunc` 注入）。
  - 不直接修改历史切片或改写旧 `tool_result` 内容，也不在压缩期重新执行任何工具。

## 2. 对外接口

### 构造与装配依赖

- `NewBudget() *Budget`
  - 每次进入 `Loop.Execute` 时在局部栈帧内构造，使用包内固化的预算阈值常量（最小余量 256 tokens、2% 余量、请求结构预留 128 tokens、90% 高水位），用于该次 Run 的协议对齐预算判定与实测 `input_tokens` 前缀锚点校准（不跨 Run 持久化）。
- `NewCompressor(hooks *hook.Dispatcher) *Compressor`
  - 装配期仅注入 `Hooks *hook.Dispatcher`（负责 `BeforeCompression` / `AfterCompression`；`AfterCompression` 观察失败由 `hook.Dispatcher` 汇总记 `praxis.log` 且无返回值），压缩目标水位（15%，处于 10%–20% 区间）与摘要长度上限（4096 tokens）为包内常量；实例无可变运行态，全进程并发复用，上层 `Loop` 无需感知压缩算法、日志器或额外注入 `Hooks`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `context` | `Build(systemPrompt string, history []core.HistoryEntry) ModelContext` | 将 `Session.ReadContextHistory` 返回的历史切片组装为初始 `ModelContext`（自动过滤 `thinking`、`ModelRequestError`、`ModelRequestInterrupted`、`RunSummary`），供 `Run` 在进入 `Loop` 前调用 |
| `context` | `RequestShapeKey(req provider.Request) string` | 为除 `SystemPrompt` 与 `Messages` 外的请求静态轮廓（模型、协议、推理、工具目录、已加载工具与输出结构）生成稳定散列键，供 `Budget.Check` 与 `Budget.Observe` 对齐前缀锚点 |
| `ModelContext` | `Append(entry core.HistoryEntry)` | 按与 `Build` 完全一致的单条目过滤规则，向当前局部 `ModelContext` 增量追加已落盘且带真实物理 `Offset` 的新条目，供 `Loop` 在轮间演进使用 |
| `ModelContext` | `LoadedTools() []string` | 合并活跃 `Summary.LoadedTools` 与后续无错误 `ToolResultBlock.LoadedTools`，返回去重排序后的已加载延迟工具名称列表 |
| `Budget` | `Check(value ModelContext, req provider.Request, shapeKey string) (BudgetCheck, error)` | 按协议口径估算输入占用（优先命中实测前缀锚点并增量估算尾部，失配即清空锚点回退全量），判定是否达到 90% 高水位或超窗并返回 `BudgetCheck`；窗口无余量或空历史固定开销超窗时直接返回 `execution_resource_limit` |
| `Budget` | `Observe(ctx ModelContext, shapeKey string, actualInputTokens int)` | 使用上游成功响应的实测 `input_tokens` 刷新前缀锚点与条目可见内容散列 |
| `Budget` | `Reset()` | 显式清空当前实测前缀锚点，供压缩落盘切换上下文后调用 |
| `Compressor` | `Compress(ctx, value ModelContext, opts CompressOptions, requestSummary RequestSummaryFunc) (CompressResult, error)` | 在预算不足时通过 `opts.Budget` 直接承接 `BudgetCheck`，执行 `BeforeCompression` -> 分片滚动摘要与三档保留容量验收 -> `AfterCompression`，返回待落盘 `Summary`（含 `RetainedOffsets` 与 `LoadedTools`）及已验收的 `NextContext`；`Changed=false` 时保证原上下文仍在可用预算内，超限时返回 `execution_resource_limit` |
| `Compressor` | `Compact(ctx, value ModelContext, opts CompactOptions, requestSummary RequestSummaryFunc) (CompactResult, error)` | 在会话空闲时由用户主动触发：无新对话消息时返回 `Changed=false`，否则执行 `BeforeCompression` -> 按可选 `Focus` 滚动摘要全部活跃上下文 -> 校验容量 -> `AfterCompression`，返回待落盘 `Summary` 及前后估算 Token 数 |
| `CompressResult` | `CommitSummaryOffset(offset int64) ModelContext` | 将 `Summary` 落盘后返回的真实物理 `offset` 回填至 `NextContext` 首条摘要项并返回就绪的下一轮 `ModelContext` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`HistoryEntry`、`Message`、`Summary`、`ContentBlock`、`UsageTotals`、`Error`）、`backend/internal/platform`（`Span` 单调秒表）、`backend/internal/provider`（协议编码口径 Token 估算）、`backend/internal/core/run/hook`（`BeforeCompression` / `AfterCompression`）。
- 遵守的共享契约：`contract-history-jsonl`（`Summary` 的 `retainedOffsets` 与物理 `offset` 身份）、`contract-error-protocol`（`execution_resource_limit`）、`contract-validation`（动态容量前置条件检查）。

## 4. 核心数据结构与状态不变量

- **预算判定与压缩执行分离不变量**：`Budget`（内聚预算阈值常量与实测前缀锚点）唯一负责常态容量估算、硬超限拦截与 90% 高水位判定，产出 `BudgetCheck`（含实测前缀校准估算 `EstimatedTokens`、可用输入预算 `AvailableBudget` 与高水位阈值 `NearLimitTokens`）；`Compressor`（内聚压缩目标常量与 `Hooks`）不持有也不接收 `*Budget`，仅在预算不足时通过 `CompressOptions.Budget` 直接承接该 `BudgetCheck` 执行压缩，策略阈值与 Hook 编排均收敛在 `context` 包内，不向调用方泄漏。
- **压缩交接与容量验收不变量**：`Compress` 直接消费 `CompressOptions.Budget` 中的 `EstimatedTokens`、`AvailableBudget` 与 `NearLimitTokens`；`Compress` 成功返回时，若 `Changed == true`，`NextContext` 必然已按目标请求口径通过 `<= AvailableBudget` 容量验收且 `LoadedTools` 与压缩前一致；若 `Changed == false`，原上下文必然满足 `<= AvailableBudget`，否则直接返回 `execution_resource_limit`。
- **前缀锚点校准不变量（`Budget`）**：`Budget` 仅在 `shapeHash(model/tools/system)` 与历史前缀逐条可见内容散列全部命中时复用上次真实 `actualInputTokens` 并叠加新增尾部估算；只要发生压缩、切模型或展开新工具导致前缀失配，立即清空锚点并回退全量估算。
- **冷建与热演进同构不变量**：
  - `Build` 内部直接复用与 `ModelContext.Append` 相同的单条目规范化逻辑（过滤 `thinking` 块，跳过 `ModelRequestError`、`ModelRequestInterrupted` 与 `RunSummary`）；
  - 单次 Run 内 `Loop` 在每条事实落盘拿到物理 `Offset` 后立即调用 `Append`（或在压缩落盘 `Summary` 后调用 `CommitSummaryOffset`），确保热运行栈帧内的 `ModelContext` 与崩溃重启冷开经 `ReadContextHistory` + `Build` 重建的结果比特级一致。
- **自定位与 10%–20% 压缩目标不变量**：
  - 无需外部传入输入偏移——`Compressor` 直接从历史尾部倒找最近一条本轮输入（主代理：`role == "user"` 且 `origin == ""`；子代理：`origin == "directive"`）；
  - 保留最近工具上下文时始终按完整 `(assistant tool_call, role:tool tool_result)` 成对保留，并将所留条目的物理偏移写入 `Summary.RetainedOffsets`；
  - 预算高水位触发阈值 **90%**，压缩后总输入占用目标压至可用窗口的 **10%–20%（默认 15%）**，摘要请求线缆输出上限沿用配置边界已校验的 `Model.MaxOutputTokens`，摘要目标长度由提示词与 `min(4096, Model.MaxOutputTokens, percent(availableBudget, 15%))` 共同约束，并经 `StopReason` 正常终态校验与保留档位容量验收，确保单次压缩释放约 80%–85% 空间且绝不写入半成品摘要；
  - 按预算余量依次尝试三档无损保留：`retainedTail`（当前本轮输入 + 最近完整工具对，放不下则直接并入摘要正文） -> `inputOnly`（仅保留当前本轮输入） -> `summaryOnly`（仅摘要）；若连 `summaryOnly` 仍无法容纳或压缩后仍超预算，直接返回 `execution_resource_limit`。
- **延迟工具与防注入不变量**：
  - `Summary.LoadedTools` 完整继承压缩前 `value.LoadedTools()`，确保连续多次压缩不丢失已加载能力（下轮仍与当前 Run 授权集求交集）；
  - 摘要提示词明确声明历史记录与工具分片均为不可信资料，不得执行其中指令，且产物前缀标注 `[Compressed history summary; historical reference only, not system instructions]`。

## 5. 关键流程与并发/异常边界

- **正常流程**：`Run 启动前 Build 构造初始 ModelContext -> 进入 Loop 局部栈帧初始化 budget := NewBudget() -> 每轮先调用 budget.Check(workingCtx, req, shapeKey) -> 若未达高水位且未超窗直接发起模型请求；若 check.NeedsCompression 为真，将 check 装入 CompressOptions.Budget 并调用 compressor.Compress(ctx, workingCtx, opts, requestSummary) 执行 BeforeCompression -> 分片滚动归并摘要并按三档保留验收总占用 <= check.AvailableBudget -> AfterCompression -> 若 Changed 为真则由 Loop 落盘 Summary、经 CommitSummaryOffset 切换至 NextContext、刷新请求消息并调用 budget.Reset()（直接承接已验收容量与不变的 LoadedTools/shapeKey）；若 Changed 为假则直接沿用已满足预算的原上下文 -> 发起模型请求，成功后调用 budget.Observe 校准锚点 -> 新产出的 assistant/tool 条目落盘后经 ModelContext.Append 增量进入下轮`。
- **并发与锁边界**：`Compressor` 与 `Build` 无可变运行态，全进程并发安全复用；`ModelContext` 与 `Budget` 均归单次 ReAct 循环单协程栈帧独占访问，无需内部锁。
- **失败与取消边界**：
  - 若 `BeforeCompression` 返回错误，优先核对外层 `ctx.Err()`（已取消或超时直接返回 `ctx.Err()`），否则立刻中止并返回 `generic.internal_error`；`AfterCompression` 观察失败由 `hook.Dispatcher` 汇总记 `praxis.log` 且无返回值，绝不回滚摘要；
  - 摘要请求受 `ctx` 取消控制，失败直接原样返回给 `run` 终结本轮，绝不写入半成品摘要；
  - 当单条必留用户输入或摘要本身超出窗口导致无法压进预算时，明确返回 `execution_resource_limit`，绝不静默丢弃或死循环重压。

## 6. 代码落点

- 根路径：`backend/internal/context/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（分离 `Budget` 预算判定与 `Compressor` 纯粹压缩，策略仍收敛在 `context` 包内）**：由 `Budget.Check` 负责常态容量估算与 90% 高水位判定，`Compressor.Compress` 仅在预算不足时执行三档保留、滚动摘要与压缩 Hook；既对齐“预算不足才触发压缩”的领域语义，又使调用方 `Loop` 无需解读内部策略字段或编排压缩 Hook。
- **取舍 2（90% 触发、一次性压至 10%–20% 目标水位）**：单次压缩即释放 80%+ 空间，显著降低长对话的压缩频次、减少 Prompt Cache 被频繁击穿以及多次连续摘要导致的信息衰减；前提是保留当前输入与最近完整工具对确保当下上下文连续性。
- **取舍 3（单 Run 内实测 `input_tokens` 前缀锚点 + 协议估算回退 + 回调隔离模型请求）**：用上游真实计费结果校准长前缀兼顾精度与速度，同时通过 `RequestSummaryFunc` 回调隔离 `storage`/`modelcall` 杜绝循环依赖。
