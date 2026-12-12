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
  - 封装主、子代理共用的纯净无状态多轮 ReAct 迭代引擎 `Loop`：接收调用方（`Run`）已构建好的初始 `context.ModelContext`、本次运行期参数 `LoopParams` 与单轮业务回调 `LoopCallback`，在单次执行栈帧内维护局部 `workingCtx` 与 `context.Budget`，循环推进“预算检查（`budget.Check`） -> 预算不足时按需压缩（`compressor.Compress`，非流式 `CompleteSummary`） -> 模型推理（流式 `StreamIteration`） -> 委派 `toolexecution.Executor` 执行工具批 -> 实时落盘本 Agent 历史并增量演进上下文 -> 通过 `LoopCallback.OnTurnEnded` 回报本轮 `TurnResult`”，确保 `turn_started` / `turn_ended` 严格成对闭合与 `MaxTurns` 上限护栏。
- **不负责**：
  - **构造期零全局 `Emitter` 依赖**：不持有全局事件总线，不构造 `core.EventSource`；单轮内的进度载荷统一通过 `LoopParams.Emit` 汇流至 `Run` 的唯一事件出口。
  - **不感知重试策略、模型请求 Hook、阶段名或 `ModelRequestError`/`ModelRequestInterrupted` 落盘**（由 `Run` 直接通过 `LoopParams.CompleteSummary` 与 `LoopParams.StreamIteration` 传入已绑定 `modelcall.Retry` 与单次尝试记账的函数）。
  - 不负责落盘初始输入消息或从历史构建初始 `ModelContext`（主输入由 Coordinator 在正式启动前同步提交，正式 Run 进入循环前完成上下文装载）。
  - 不解读预算阈值或压缩策略细节，也不编排压缩 Hook（`BudgetPolicy` 仅透传构造单次 `context.Budget`，压缩目标水位与 Hook 全部内聚在 `context.Compressor` 内部）。
  - **不依赖 `approval` 包**：审批实现完全归属主代理 `Run`；`Loop` 仅在调用 `toolexecution.Executor.ExecuteBatch` 时原样透传可选 `toolexecution.Authorizer` 接口（主代理非空，子代理为 `nil`），零 `approval` 包依赖。
  - 不承担代理间消息插话或主子调度：`Loop` 是纯粹的单 Agent 多轮推理循环；子代理过程汇报走 `report_to_main` 工具、终态汇报由子代理 `Run` 在 `OnTurnEnded` / `settle` 完成，主代理通过 `wait_subagent` 获取汇报。
  - 不承担 `run_started`、`SubagentGroup.CloseAndWait`、`run_summary` 同步刷盘与 `run_ended` / `run_exited_uncommitted` 终态结算（归属同包 `Run`）。

## 2. 构造与方法清单

### 构造与装配依赖

- `NewLoop(budgetPolicy context.BudgetPolicy, compressor *context.Compressor, toolExecutor *toolexecution.Executor, maxTurns int) *Loop`
  - 仅注入进程级只读策略、无状态协作引擎与轮次上限（构造期零 `Emitter`、零 `Hooks`、零 `RetryPolicy`、零 `approval`、零运行期参数）：
    - `budgetPolicy`：透传给单次 Run 局部 `context.NewBudget(budgetPolicy)` 的只读预算策略；
    - `compressor`：预算不足时调用的自动压缩器（内聚压缩目标水位与压缩前后 Hook）；
    - `toolExecutor`：构造期零 `Emitter` 的工具批门控与只读并发/写串行调度器；
    - `maxTurns`：单次 Run 迭代轮次上限护栏（防止异常模型陷入无限工具循环）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Loop` | `Execute(ctx context.Context, modelCtx context.ModelContext, params LoopParams, callback LoopCallback) error` | 唯一对外入口：基于已构建的 `modelCtx` 驱动多轮 ReAct 直至无工具调用、达轮次上限、失败或取消；进度载荷经 `params.Emit` 汇流至 `Run`，每轮结束通过 `callback.OnTurnEnded` 交出 `TurnResult`，仅返回 `error` |
| `LoopCallback`（业务状态回调） | `OnTurnEnded(ctx context.Context, result TurnResult) error` | 单方法对内业务回调：每轮闭合后交出本轮 `TurnResult`（含状态、消息与增量 `core.RunStats`），由 `Run` 原子更新轮数/用量统计并由子代理 `Run` 记录最新正文用于向主代理汇报；返回非 nil 错误时中止循环 |

> **内部私有步骤（不对外暴露）**：单轮闭合 `runTurn` 与摘要非流式请求回调封装均为 `Loop` 内部私有辅助逻辑，不作为公开能力暴露。

## 3. 核心数据结构与不变量

- **`LoopParams`（单次执行的运行期参数，由 `Run` 构造传入，非 `Config`）**：
  - `RunID string`（供 `CompressOptions` 与 `BatchRequest` 传递运行标识）、`Session *session.Session`（提供 `ID()`、`ProjectPath()` 与写当前 Agent 日志的 `AppendHistory`）、`Agent *session.Agent`（当前执行的主代理或子代理自身）、`Model core.ModelConfig`、`CompleteSummary func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error)`（非流式摘要请求入口）、`StreamIteration func(ctx context.Context, turnID string, req provider.Request, onDelta func(modelcall.Delta)) (modelcall.Response, error)`（流式推理请求入口）、`Tools *tools.ToolSet`（本次 Run 冻结的授权工具集，提供 `Immediate`、`Deferred`、`FilterLoaded` 与 `Resolve`）、`Authorizer toolexecution.Authorizer`（可选；主代理为 `*approval.RunGate`，子代理为 `nil`）、`Emit func(turnID string, payload core.EventPayload)`（由 `Run` 预绑定 `(ProjectID, SessionID, AgentID, RunID)` 的唯一运行期事件投递函数）。
- **`TurnResult`（单轮聚合产出，通过 `LoopCallback.OnTurnEnded` 交付给 `Run`）**：
  - `TurnID string`、`Status string`（`completed|failed|interrupted`）、`AssistantMessage *core.Message`、`ToolMessage *core.Message`、`Stats core.RunStats`（本轮增量轮数、模型请求数含摘要/重试/`auto` 审核、工具步数与 `UsageTotals`）、`HasToolCalls bool`。
- **无状态复用与局部演进不变量**：
  - `Loop` 实例零可变字段，全进程并发主/子 Run 共享复用；单次运行的 `workingCtx`（初始化自入参 `modelCtx`）、`budget := context.NewBudget(l.budgetPolicy)` 与轮次计数 `turnCount` 全部存活在 `Execute` 栈帧内，结束即释放；
  - 轮内新产出的 `Summary`、`assistant`、`role: tool` 均立即通过 `params.Session.AppendHistory(ctx, params.Agent, item)` 写入当前 Agent 自己的 `.jsonl` 拿到真实物理 `Offset`（同时由 `Session` 推 `history_appended`），再通过 `workingCtx.Append(item)` / `res.CommitSummaryOffset(offset)` 演进至下一轮；单 Agent 单写者保证了热运行栈帧内的 `workingCtx` 与崩溃重启冷开 `ReadContextHistory + context.Build` 100% 比特级一致。
- **回合事件成对与统计不漏账不变量**：
  - 每次进入单轮并经 `params.Emit` 投递 `core.TurnStarted` 后，无论成功、模型失败、工具致命错误还是 `ctx` 取消，退出前必须对称投递 `core.TurnEnded(completed|failed|interrupted)` 并调用 `callback.OnTurnEnded(ctx, turnResult)` 交付本轮已发生的增量 `Stats`（含模型失败/重试返回中携带的累计 `Attempts` 与 `TotalUsage`），确保失败或中断轮次的摘要与重试消耗不漏账；
  - 同轮全部工具回执必须打包为单条 `role: tool` 消息一次调用 `AppendHistory` 原子落盘，绝不与 `assistant(tool_call)` 拆散。

## 4. 执行流程与异常边界

1. **初始化局部栈帧**：在 `Execute` 内初始化 `workingCtx := modelCtx`、`budget := context.NewBudget(l.budgetPolicy)`、`turnCount := 0`；
2. **多轮迭代主循环**：
   - 循环开始前检查 `ctx.Err()` 与 `turnCount < maxTurns`（超限返回 `execution_resource_limit`）；
   - 生成 `turnID`，调用 `params.Emit(turnID, core.TurnStarted{})`，进入单轮执行并累积本轮局部 `turnStats core.RunStats`：
     1. **预算检查与预算不足时按需压缩（非流式）**：计算本轮已加载延迟工具 `loaded := params.Tools.FilterLoaded(workingCtx.LoadedTools())`，基于冻结的 `Immediate`/`Deferred` 与 `loaded` 构造本轮 `req` 与 `shapeKey := context.RequestShapeKey(req)`，调用 `check, err := budget.Check(workingCtx, req, shapeKey)`；仅当 `check.NeedsCompression` 为真时调用 `compressor.Compress(ctx, workingCtx, opts, requestSummary)`（透传 `EstimatedTokens: check.EstimatedTokens`，`requestSummary` 调用 `params.CompleteSummary(ctx, turnID, req)` 并在成败两条路径均将返回中的 `Attempts` 与 `TotalUsage` 累加至 `turnStats`）；若 `res.Changed` 为真，调 `params.Session.AppendHistory` 落盘 `res.Summary` 拿到物理 `offset`，置 `workingCtx = res.CommitSummaryOffset(offset)` 并调用 `budget.Reset()`（若必留原文或固定开销超窗，直接返回 `execution_resource_limit`）；
     2. **模型推理与落盘（流式）**：将 `workingCtx` 填入同一份 `req` 并调用 `params.StreamIteration(ctx, turnID, req, onDelta)` 发起流式推理（`onDelta` 将 `Delta` 转为 `core.TextDelta`/`ThinkingDelta`/`ToolCall` 交由 `params.Emit` 投递），无论成败均累加 `Attempts` 与 `TotalUsage` 至 `turnStats` -> 成功后调用 `budget.Observe(workingCtx, shapeKey, actualInputTokens)` 刷新前缀锚点 -> 立即调 `params.Session.AppendHistory` 落盘 `assistant` 消息并 `workingCtx.Append(assistantItem)`（保证工具执行或审批等待期间崩溃仍可完整恢复）；
     3. **无工具分支**：若模型未发起 `tool_calls`，累加 `turnStats.Turns = 1`，投递 `core.TurnEnded(completed)`，调用 `callback.OnTurnEnded(ctx, turnResult)` 后正常返回 `nil` 结束循环；
     4. **工具执行分支**：若模型发起 `tool_calls`，直接调用 `toolExecutor.ExecuteBatch(ctx, toolexecution.BatchRequest{ SessionID, AgentID, RunID, TurnID, ProjectPath, Calls, ResolveTool: func(name string) tools.Tool { return params.Tools.Resolve(name, loaded) }, Authorizer: params.Authorizer, Emit: bindTurnEmit(params.Emit, turnID) })`（单工具起止直接经 `Run` 的 `Emit` 投递，主代理审批与非流式 `auto` 审核由 `Authorizer` 内部触发；累加 `ToolCalls` 与审核消耗至 `turnStats`）-> 打包单条 `role: tool` 消息调 `params.Session.AppendHistory` 原子落盘并 `workingCtx.Append(toolItem)` -> 累加 `turnStats.Turns = 1`，投递 `core.TurnEnded(completed)` -> 调用 `callback.OnTurnEnded(ctx, turnResult)`（若回调返回错误则中止循环）-> 递增 `turnCount` 进入下一轮。
3. **异常与取消边界**：
   - 预算超窗、压缩失败、模型不可重试失败/重试耗尽、存储写入失败、工具批致命错误或 `ctx` 取消，均先投递 `core.TurnEnded(failed|interrupted)` 并以当前已累积的 `turnStats` 调用 `callback.OnTurnEnded` 记账，再立即退出 `Execute` 将主错误返回外层 `Run` 执行统一结算；
   - 工具级可恢复失败（`tool_not_available`、`invalid_tool_call`、`tool_risk_denied`、`tool_approval_denied`、`tool_execution_failed`、`tool_output_save_failed`、`tool_timeout`、`tool_interrupted`）由 `toolexecution.Executor` 封装在 `BatchResult.Results` 中打包入 `role: tool` 回执，不中断 `Loop`，经 `workingCtx.Append` 进入下一轮交由模型自主修正。
