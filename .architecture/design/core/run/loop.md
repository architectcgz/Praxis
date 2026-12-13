---
id: design-run-loop
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, design-core, design-session, design-context, design-modelcall, design-tools, design-toolexecution, design-run]
read_when: 开发或修改纯净无状态单 Agent ReAct 多轮循环、局部上下文演进、预算检查与按需压缩触发、直连工具批调度或每轮记账回调时读取。
---

# ReAct 多轮推理循环（`loop`）子设计

## 1. 主题边界

- **负责**：
  - 封装主、子代理共用的包内私有纯净无状态多轮 ReAct 迭代引擎 `loop`：接收调用方（`Run`）已构建好的初始 `context.ModelContext`、本次运行期参数 `loopParams` 与每轮记账回调 `recordTurn func(turnResult)`，在单次执行栈帧内维护局部 `value` 与 `context.Budget`，循环推进“预算检查（`budget.Check`） -> 预算不足时按需压缩（`compressor.Compress`，传入完整 `BudgetCheck` 与非流式 `completeSummary`） -> 模型推理（流式 `streamIteration`） -> 委派 `toolexecution.Executor` 执行工具批 -> 实时落盘本 Agent 历史并增量演进上下文 -> 通过 `recordTurn` 回报本轮 `turnResult`”，确保 `turn_started` / `turn_ended` 严格成对闭合与单次 Run 最多 100 轮上限护栏。
- **不负责**：
  - **不感知重试策略、模型请求 Hook、阶段名或 `ModelRequestError`/`ModelRequestInterrupted` 落盘**（由 `Run` 直接通过 `loopParams.completeSummary` 与 `loopParams.streamIteration` 传入已绑定 `modelcall.Retry` 与单次尝试记账的函数）。
  - 不负责落盘初始输入消息或从历史构建初始 `ModelContext`（主输入由 Coordinator 在正式启动前同步提交，正式 Run 进入循环前完成上下文装载）。
  - 不解读预算阈值或压缩策略细节，也不编排压缩 Hook（预算阈值与压缩目标水位、Hook 均全部内聚在 `context` 包内部）。
  - **不依赖 `approval` 包**：审批实现完全归属主代理 `Run`；`loop` 仅在调用 `toolexecution.Executor.ExecuteBatch` 时原样透传可选 `toolexecution.Authorizer` 接口（主代理非空，子代理为 `nil`），零 `approval` 包依赖。
  - 不承担代理间消息插话或主子调度：`loop` 是纯粹的单 Agent 多轮推理循环；子代理过程汇报走 `report_to_main` 工具、终态汇报由子代理 `Run` 在 `recordTurn` / `settle` 完成，主代理通过 `wait_subagent` 获取汇报。
  - 不承担 `run_started`、`SubagentGroup.CloseAndWait`、`run_summary` 同步刷盘与 `run_ended` / `run_exited_uncommitted` 终态结算（归属同包 `Run`）。

## 2. 包内私有结构与入口

### 构造与依赖复用

- `loop` 为 `backend/internal/core/run` 包内私有轻量值结构体，不向包外暴露，由 `Run.iterate` 直接复用 `CoordinatorDependencies` 注入的只读共享组件（零可变请求态）：
  - `emitter func(core.Event)`：跨会话共享的事件发射出口；
  - `compressor *context.Compressor`：预算不足时调用的自动压缩器（内聚压缩目标水位与压缩前后 Hook）；
  - `executor *toolexecution.Executor`：工具批门控与只读并发/写串行调度器；
  - 单次 Run 最大轮次（100）、历史追加超时（30 秒）与压缩摘要超时（2 分钟）为 `run` 包内常量。

### 包内入口清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `loop` | `execute(ctx context.Context, value context.ModelContext, p loopParams, recordTurn func(turnResult)) error` | 包内驱动入口：基于已构建的 `value` 驱动多轮 ReAct 直至无工具调用、达轮次上限、失败或取消；每轮按值副本补齐 `source.TurnID` 后经 `emitter` 发射事件，每轮结束无论成败均通过 `recordTurn` 交出 `turnResult`，仅返回 `error` |

> **内部私有步骤（不对外暴露）**：单轮执行 `executeTurn`、请求准备 `prepareRequest` 与工具批调用 `executeTools` 均为 `loop` 内部私有辅助逻辑。

## 3. 核心数据结构与不变量

- **`loopParams`（包内私有，单次执行的运行期参数，由 `Run` 构造传入）**：
  - `source core.EventSource`（由 `Run` 预填 `(ProjectID, SessionID, AgentID, RunID)`，`loop` 每轮在值副本上补齐 `TurnID`）、`sess *session.Session`（提供 `ProjectPath()` 与写当前 Agent 日志的 `AppendHistory`）、`agent *session.Agent`（当前执行的主代理或子代理自身）、`model core.ModelConfig`、`tools *tools.ToolSet`（本次 Run 冻结的授权工具集，提供 `Immediate`、`Deferred`、`FilterLoaded` 与 `Resolve`）、`authorizer toolexecution.Authorizer`（可选；主代理为 `*approval.RunGate`，子代理为 `nil`）、`streamIteration func(context.Context, string, provider.Request, func(modelcall.Delta)) (modelcall.Response, error)`、`completeSummary func(context.Context, string, provider.Request) (modelcall.Response, error)`。
- **`turnResult`（包内私有，单轮聚合产出，通过 `recordTurn` 交付给 `Run`）**：
  - `status core.TurnStatus`（`completed|failed|interrupted`）、`assistantMessage *core.Message`、`stats core.RunStats`（本轮增量轮数、模型请求数含摘要/重试/`auto` 审核、工具步数与 `UsageTotals`）、`hasToolCalls bool`。
- **无状态复用与局部演进不变量**：
  - `loop` 实例零可变字段，全进程并发主/子 Run 共享复用；单次运行的 `value`、`budget := context.NewBudget()` 与每轮 `turn` 状态全部存活在 `execute` 栈帧内，结束即释放；
  - 轮内新产出的 `Summary`、`assistant`、`role: tool` 均立即通过 `p.sess.AppendHistory(commitCtx, p.agent, p.source.RunID, entry)` 写入当前 Agent 自己的 `.jsonl` 拿到真实物理 `Offset`（同时由 `Session` 推 `history_appended`），再通过 `value.Append(entry)` / `result.CommitSummaryOffset(entry.Offset)` 演进至下一轮；单 Agent 单写者保证了热运行栈帧内的 `value` 与崩溃重启冷开 `ReadContextHistory + context.Build` 100% 比特级一致。
- **回合事件成对与统计不漏账不变量**：
  - 每次进入单轮并发射 `core.TurnStarted` 后，无论成功、模型失败、工具批中止还是 `ctx` 取消，退出前必须对称发射 `core.TurnEnded(completed|failed|interrupted)` 并调用 `recordTurn(t.result)` 交付本轮已发生的增量 `stats`（含模型失败/重试返回中携带的累计 `Attempts` 与 `TotalUsage`）与最新答复正文，确保失败或中断轮次的摘要与重试消耗不漏账；
  - 同轮全部工具回执必须打包为单条 `role: tool` 消息一次调用 `AppendHistory` 原子落盘，绝不与 `assistant(tool_call)` 拆散。

## 4. 执行流程与异常边界

1. **初始化局部栈帧**：在 `execute` 内初始化 `budget := context.NewBudget()`；
2. **多轮迭代主循环（上限 100 轮，超限返回 `execution_resource_limit`）**：
   - 循环开始前检查 `ctx.Err()`；
   - 为本轮值副本补齐 `t.params.source.TurnID = platform.NewTurnID()`，经 `l.emitter` 发射 `core.TurnStarted{}`，进入 `executeTurn`：
     1. **预算检查与预算不足时按需压缩（非流式）**：计算本轮已加载延迟工具 `loaded := p.tools.FilterLoaded(value.LoadedTools())`，基于冻结的 `Immediate`/`Deferred` 与 `loaded` 构造本轮 `req` 与 `shape := context.RequestShapeKey(req)`，调用 `check, err := budget.Check(*value, req, shape)`；仅当 `check.NeedsCompression` 为真时将完整 `Budget: check` 随 `context.CompressOptions` 交给 `l.compressor.Compress(ctx, *value, opts, summarize)`（`summarize` 附带 2 分钟摘要超时调用 `p.completeSummary` 并在成败路径均记录 `Attempts` 与 `TotalUsage`）；若 `Compress` 返回成功且 `result.Changed` 为真，以 30 秒提交超时调 `p.sess.AppendHistory` 落盘 `result.Summary` 拿到物理 `Offset`，更新 `*value = result.CommitSummaryOffset(entry.Offset)`、调用 `budget.Reset()` 并更新 `req.Messages = value.Entries`（摘要保留原 `LoadedTools` 且 `Compress` 保证成功返回时处于预算内，直接进入推理请求）；若必留原文或固定开销超窗，由 `Compress` 直接返回 `execution_resource_limit`；
     2. **模型推理与落盘（流式）**：调用 `p.streamIteration(ctx, source.TurnID, req, emitDelta)` 发起流式推理（`emitDelta` 将 `Delta` 转为 `core.TextDelta`/`ThinkingDelta`/`ToolCall` 经 `l.emitter` 投递），无论成败均记录 `Attempts` 与 `TotalUsage` -> 成功后调用 `budget.Observe(*value, shape, actualInputTokens)` 刷新前缀锚点 -> 立即调 `appendMessage` 落盘 `assistant` 消息并追加至 `value`（保证工具执行或审批等待期间崩溃仍可完整恢复）；
     3. **无工具分支**：若模型未发起 `tool_calls`，返回 `ctx.Err()`，外层累加 `Turns = 1`、发射 `core.TurnEnded(completed)` 并回调 `recordTurn` 后正常结束循环；
     4. **工具执行分支**：若模型发起 `tool_calls`，直接调用 `l.executor.ExecuteBatch(ctx, toolexecution.BatchRequest{Source, ProjectPath, Calls, ResolveTool: func(name string) (tools.Tool, *tools.CallError) { return p.tools.Resolve(name, loaded) }, Authorizer})`（累加 `ToolCalls` 与审核消耗至本轮 `stats`）-> 打包单条 `role: tool` 消息调 `appendMessage` 原子落盘并追加至 `value` -> 发射 `core.TurnEnded(completed)` 并回调 `recordTurn` -> 进入下一轮。
3. **异常与取消边界**：
   - 预算超窗、压缩失败、模型不可重试失败/重试耗尽、存储写入失败、工具批中止错误或 `ctx` 取消，均先发射 `core.TurnEnded(failed|interrupted)` 并以当前已累积的 `stats` 调用 `recordTurn` 记账，再立即退出 `execute` 将主错误返回外层 `Run` 执行统一结算；
   - 工具级可恢复失败（`tool_not_available`、`invalid_tool_call`、`tool_risk_denied`、`tool_approval_denied`、`tool_execution_failed`、`tool_output_save_failed`、`tool_timeout`、`tool_interrupted`）由 `toolexecution.Executor` 封装在 `BatchResult.Results` 中打包入 `role: tool` 回执，不中断 `loop`，经 `value.Append` 进入下一轮交由模型自主修正。
