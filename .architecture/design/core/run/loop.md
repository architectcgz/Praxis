---
id: design-run-loop
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, design-core, design-session, design-context, design-modelcall, design-tools, design-toolexecution, design-run]
read_when: 开发或修改纯净无状态单 Agent ReAct 多轮循环、局部上下文演进、预算检查与按需压缩触发、直连工具批调度或 LoopCallback.OnTurnEnded 回调时读取。
---

# ReAct 多轮推理循环（`loop`）子设计

## 1. 主题边界

- **负责**：
  - 封装主、子代理共用的纯净无状态多轮 ReAct 迭代引擎 `Loop`：接收调用方（`Run`）已构建好的初始 `context.ModelContext`、本次运行期参数 `LoopParams` 与单轮业务回调 `LoopCallback`，在单次执行栈帧内维护局部 `value` 与 `context.Budget`，循环推进“预算检查（`budget.Check`） -> 预算不足时按需压缩（`compressor.Compress`，非流式 `CompleteSummary`） -> 模型推理（流式 `StreamIteration`） -> 委派 `toolexecution.Executor` 执行工具批 -> 实时落盘本 Agent 历史并增量演进上下文 -> 通过 `LoopCallback.OnTurnEnded` 回报本轮 `TurnResult`”，确保 `turn_started` / `turn_ended` 严格成对闭合与 `MaxTurns` 上限护栏。
- **不负责**：
  - **不感知重试策略、模型请求 Hook、阶段名或 `ModelRequestError`/`ModelRequestInterrupted` 落盘**（由 `Run` 直接通过 `LoopParams.CompleteSummary` 与 `LoopParams.StreamIteration` 传入已绑定 `modelcall.Retry` 与单次尝试记账的函数）。
  - 不负责落盘初始输入消息或从历史构建初始 `ModelContext`（主输入由 Coordinator 在正式启动前同步提交，正式 Run 进入循环前完成上下文装载）。
  - 不解读预算阈值或压缩策略细节，也不编排压缩 Hook（`BudgetPolicy` 仅透传构造单次 `context.Budget`，压缩目标水位与 Hook 全部内聚在 `context.Compressor` 内部）。
  - **不依赖 `approval` 包**：审批实现完全归属主代理 `Run`；`Loop` 仅在调用 `toolexecution.Executor.ExecuteBatch` 时原样透传可选 `toolexecution.Authorizer` 接口（主代理非空，子代理为 `nil`），零 `approval` 包依赖。
  - 不承担代理间消息插话或主子调度：`Loop` 是纯粹的单 Agent 多轮推理循环；子代理过程汇报走 `report_to_main` 工具、终态汇报由子代理 `Run` 在 `OnTurnEnded` / `settle` 完成，主代理通过 `wait_subagent` 获取汇报。
  - 不承担 `run_started`、`SubagentGroup.CloseAndWait`、`run_summary` 同步刷盘与 `run_ended` / `run_exited_uncommitted` 终态结算（归属同包 `Run`）。

## 2. 构造与方法清单

### 构造与装配依赖

- `&Loop{...}`（由 `bootstrap` 装配期构造并只读共享，零可变请求态）：
  - `Emitter func(core.Event)`：跨会话共享的事件发射出口；
  - `BudgetPolicy context.BudgetPolicy`：透传给单次 Run 局部 `context.NewBudget(budgetPolicy)` 的只读预算策略；
  - `Compressor *context.Compressor`：预算不足时调用的自动压缩器（内聚压缩目标水位与压缩前后 Hook）；
  - `Executor *toolexecution.Executor`：工具批门控与只读并发/写串行调度器；
  - `MaxTurns int`：单次 Run 迭代轮次上限护栏（防止异常模型陷入无限工具循环）；
  - `CommitTimeout time.Duration`、`SummaryTimeout time.Duration`：历史追加与压缩摘要限时。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Loop` | `Execute(ctx context.Context, value context.ModelContext, p LoopParams, cb LoopCallback) error` | 唯一对外入口：基于已构建的 `value` 驱动多轮 ReAct 直至无工具调用、达轮次上限、失败或取消；每轮按值副本补齐 `Source.TurnID` 后经 `Emitter` 发射事件，每轮结束通过 `cb.OnTurnEnded` 交出 `TurnResult`，仅返回 `error` |
| `LoopCallback`（业务状态回调） | `OnTurnEnded(ctx context.Context, result TurnResult) error` | 单方法对内业务回调：每轮闭合后交出本轮 `TurnResult`（含状态、消息与增量 `core.RunStats`），由 `Run` 原子更新轮数/用量统计并由子代理 `Run` 记录最新正文用于向主代理汇报；返回非 nil 错误时中止循环 |

> **内部私有步骤（不对外暴露）**：单轮执行 `executeTurn`、请求准备 `prepareRequest` 与工具批调用 `executeTools` 均为 `Loop` 内部私有辅助逻辑，不作为公开能力暴露。

## 3. 核心数据结构与不变量

- **`LoopParams`（单次执行的运行期参数，由 `Run` 构造传入）**：
  - `Source core.EventSource`（由 `Run` 预填 `(ProjectID, SessionID, AgentID, RunID)`，`Loop` 每轮在值副本上补齐 `TurnID`）、`Session *session.Session`（提供 `ProjectPath()` 与写当前 Agent 日志的 `AppendHistory`）、`Agent *session.Agent`（当前执行的主代理或子代理自身）、`Model core.ModelConfig`、`Tools *tools.ToolSet`（本次 Run 冻结的授权工具集，提供 `Immediate`、`Deferred`、`FilterLoaded` 与 `Resolve`）、`Authorizer toolexecution.Authorizer`（可选；主代理为 `*approval.RunGate`，子代理为 `nil`）、`StreamIteration func(context.Context, string, provider.Request, func(modelcall.Delta)) (modelcall.Response, error)`、`CompleteSummary func(context.Context, string, provider.Request) (modelcall.Response, error)`。
- **`TurnResult`（单轮聚合产出，通过 `LoopCallback.OnTurnEnded` 交付给 `Run`）**：
  - `TurnID string`、`Status core.TurnStatus`（`completed|failed|interrupted`）、`AssistantMessage *core.Message`、`ToolMessage *core.Message`、`Stats core.RunStats`（本轮增量轮数、模型请求数含摘要/重试/`auto` 审核、工具步数与 `UsageTotals`）、`HasToolCalls bool`。
- **无状态复用与局部演进不变量**：
  - `Loop` 实例零可变字段，全进程并发主/子 Run 共享复用；单次运行的 `value`、`budget := context.NewBudget(l.BudgetPolicy)` 与每轮 `turn` 状态全部存活在 `Execute` 栈帧内，结束即释放；
  - 轮内新产出的 `Summary`、`assistant`、`role: tool` 均立即通过 `p.Session.AppendHistory(commitCtx, p.Agent, p.Source.RunID, entry)` 写入当前 Agent 自己的 `.jsonl` 拿到真实物理 `Offset`（同时由 `Session` 推 `history_appended`），再通过 `value.Append(entry)` / `result.CommitSummaryOffset(entry.Offset)` 演进至下一轮；单 Agent 单写者保证了热运行栈帧内的 `value` 与崩溃重启冷开 `ReadContextHistory + context.Build` 100% 比特级一致。
- **回合事件成对与统计不漏账不变量**：
  - 每次进入单轮并发射 `core.TurnStarted` 后，无论成功、模型失败、工具批中止还是 `ctx` 取消，退出前必须对称发射 `core.TurnEnded(completed|failed|interrupted)` 并调用 `cb.OnTurnEnded(ctx, t.result)` 交付本轮已发生的增量 `Stats`（含模型失败/重试返回中携带的累计 `Attempts` 与 `TotalUsage`），确保失败或中断轮次的摘要与重试消耗不漏账；
  - 同轮全部工具回执必须打包为单条 `role: tool` 消息一次调用 `AppendHistory` 原子落盘，绝不与 `assistant(tool_call)` 拆散。

## 4. 执行流程与异常边界

1. **初始化局部栈帧**：在 `Execute` 内初始化 `budget := context.NewBudget(l.BudgetPolicy)`；
2. **多轮迭代主循环（上限 `l.MaxTurns`，超限返回 `execution_resource_limit`）**：
   - 循环开始前检查 `ctx.Err()`；
   - 为本轮值副本补齐 `t.params.Source.TurnID = platform.NewTurnID()`，经 `l.Emitter` 发射 `core.TurnStarted{}`，进入 `executeTurn`：
     1. **预算检查与预算不足时按需压缩（非流式）**：计算本轮已加载延迟工具 `loaded := p.Tools.FilterLoaded(value.LoadedTools())`，基于冻结的 `Immediate`/`Deferred` 与 `loaded` 构造本轮 `req` 与 `shape := context.RequestShapeKey(req)`，调用 `check, err := budget.Check(*value, req, shape)`；仅当 `check.NeedsCompression` 为真时调用 `l.Compressor.Compress(ctx, *value, opts, summarize)`（`summarize` 附带 `l.SummaryTimeout` 调用 `p.CompleteSummary` 并在成败路径均记录 `Attempts` 与 `TotalUsage`）；若 `result.Changed` 为真，以 `l.CommitTimeout` 调 `p.Session.AppendHistory` 落盘 `result.Summary` 拿到物理 `Offset`，更新 `*value = result.CommitSummaryOffset(entry.Offset)` 并重置 `budget`（若必留原文或固定开销超窗，直接返回 `execution_resource_limit`）；
     2. **模型推理与落盘（流式）**：调用 `p.StreamIteration(ctx, source.TurnID, req, emitDelta)` 发起流式推理（`emitDelta` 将 `Delta` 转为 `core.TextDelta`/`ThinkingDelta`/`ToolCall` 经 `l.Emitter` 投递），无论成败均记录 `Attempts` 与 `TotalUsage` -> 成功后调用 `budget.Observe(*value, shape, actualInputTokens)` 刷新前缀锚点 -> 立即调 `appendMessage` 落盘 `assistant` 消息并追加至 `value`（保证工具执行或审批等待期间崩溃仍可完整恢复）；
     3. **无工具分支**：若模型未发起 `tool_calls`，返回 `ctx.Err()`，外层累加 `Turns = 1`、发射 `core.TurnEnded(completed)` 并回调 `cb.OnTurnEnded` 后正常结束循环；
     4. **工具执行分支**：若模型发起 `tool_calls`，直接调用 `l.Executor.ExecuteBatch(ctx, toolexecution.BatchRequest{Source, ProjectPath, Calls, ResolveTool: func(name string) (tools.Tool, *tools.CallError) { return p.Tools.Resolve(name, loaded) }, Authorizer})`（累加 `ToolCalls` 与审核消耗至本轮 `Stats`）-> 打包单条 `role: tool` 消息调 `appendMessage` 原子落盘并追加至 `value` -> 发射 `core.TurnEnded(completed)` 并回调 `cb.OnTurnEnded`（回调返回错误则中止循环）-> 进入下一轮。
3. **异常与取消边界**：
   - 预算超窗、压缩失败、模型不可重试失败/重试耗尽、存储写入失败、工具批中止错误或 `ctx` 取消，均先发射 `core.TurnEnded(failed|interrupted)` 并以当前已累积的 `Stats` 调用 `cb.OnTurnEnded` 记账，再立即退出 `Execute` 将主错误返回外层 `Run` 执行统一结算；
   - 工具级可恢复失败（`tool_not_available`、`invalid_tool_call`、`tool_risk_denied`、`tool_approval_denied`、`tool_execution_failed`、`tool_output_save_failed`、`tool_timeout`、`tool_interrupted`）由 `toolexecution.Executor` 封装在 `BatchResult.Results` 中打包入 `role: tool` 回执，不中断 `Loop`，经 `value.Append` 进入下一轮交由模型自主修正。
