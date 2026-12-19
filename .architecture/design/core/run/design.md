---
id: design-run
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-platform, design-session, design-context, design-modelcall, design-tools, design-approval, design-toolexecution, design-hook]
read_when: 开发或修改运行期调度器 Coordinator、单次主任务句柄 MainRun、会话状态查询 SessionStatus、按次注入事件回调、主/子同构执行、模型尝试重试落盘、终态结算、主动压缩或 SubagentGroup 协作收尾时读取。
---

# 任务运行与调度（`run`）设计

## 1. 职责与非职责

- **负责**：
  - `Coordinator` 作为单会话主任务槽（`mainSlot`）与运行期控制面的唯一权威持有方：统一裁定主任务（`slotRun`）与空闲主动压缩（`slotCompaction`）的互斥准入、会话运行状态查询（`SessionStatus`）、挂起审批查询与裁决路由、活跃任务取消、单 Run 精确停止、会话级停运与进程退出收敛。
  - `StartMainRun` 在持有会话短操作资格期间同步完成模型核验、占槽、分配 `RunID`、执行 `BeforeUserInput` 检查与原始 `user` 消息同步落盘；任一步失败立即释放主槽并直接返回结构化 `error`，落盘成功后同步绑定当次 `OnEvent` 回调、构造正式执行体 `agentRun` 并启动后台执行，返回 `*MainRun` 句柄。
  - 包内执行体 `agentRun` 绑定当次 `OnEvent` 回调与 `core.EventSource` 归属坐标，将其单向透传至包内私有 ReAct 循环（详见 [loop.md](./loop.md)）、主代理专属 `*approval.RunGate`、`toolexecution` 批请求与当次 `SubagentGroup`；统一维护运行计时、用量统计、三类模型尝试（`iteration`、`summary`、`risk_review`）重试与失败/中止落盘，并在唯一终态出口同步刷盘 `run_summary`、交付 `MainRunResult`。
  - 管理绑定到当次主任务生命周期的 `SubagentGroup`：托管本次主任务的子代理槽位表、单会话并发配额上限（10）、去重有序的子代理汇报队列（供 `report_to_main` 与终态回流写入、`wait_subagent` 消费）及主子严格同生共死级联收尾。
- **不负责**：
  - 不持有进程级全局 `Emitter`，不负责跨渠道流式节流、入站防抖排队、主人认证或消息格式投影（归属 `daemon` 与 `channel`）。
  - 不负责会话创建、打开、关闭、历史分页或 SQLite 元数据维护（归属 `core/session` 与 `storage`）；仅消费已取得准入的具体 `*session.Session`。
  - 不负责外部入参校验、模型底层协议编解码、上下文压缩算法或具体业务工具实现（分别归属 `daemon`/`config`、`provider`、`context` 与 `tools`）。
  - 不允许脱离主任务的后台孤儿子代理，不支持向运行中子代理追加指令（需调整方向时取消并重新委派），也不支持子代理汇报在会话空闲时自动唤醒新主任务。

## 2. 对外接口

> 纯净无状态单 Agent ReAct 多轮循环与每轮记账回调子设计详见同目录 [loop.md](./loop.md)（`design-run-loop`）。

### 构造与装配依赖

- `NewCoordinator(deps CoordinatorDependencies) *Coordinator`
  - 注入依赖：`Catalog *core.ModelCatalog`（启动期冻结只读模型目录）、`Agents core.AgentDefinitions`（启动期冻结主/子代理定义）、`Registry *tools.ToolRegistry`（并发安全工具注册表）、`ModelClient modelcall.Client`（纯净单次模型请求器）、`Compressor *context.Compressor`（上下文压缩器）、`Executor *toolexecution.Executor`（零全局事件出口的工具批执行器，按批接收 `Emit`）、`ApprovalGate *approval.Gate`（零全局事件出口的主代理审批门控，按次 `ForRun` 接收 `Emit`）、`Hooks *hook.RunDispatcher`（5 组运行期扩展钩子）与可选 `BuildSystemPrompt func(workDir string) string`（动态主系统提示词装配函数，未设置时回退至主代理静态 `Instructions`）。
  - `Coordinator` 零 `Emitter` 依赖；模型默认重试策略（最多 8 次、单次总超时 10 分钟、阶梯退避 1s/3s/5s/10s/30s）、提交超时（30 秒）、摘要超时（2 分钟）、最大轮次（100）与并发子代理上限（10）内聚为 `run` 包内常量；运行期诊断日志经进程默认 `slog` 写入 `praxis.log`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Coordinator` | `StartMainRun(ctx context.Context, sess *session.Session, req MainRunRequest) (*MainRun, error)` | 持会话短操作资格同步完成模型核验、主槽占用、分配 `RunID`、前置输入检查与用户消息同步落盘；任一步失败立即释放主槽并直接返回 `error`；落盘成功后同步构造绑定 `req.OnEvent` 的正式执行体并启动后台执行，返回 `*MainRun` 供调用方释放短操作资格后等待终态 |
| `MainRun` | `RunID() string` | 返回本次主任务已分配的只读 `RunID`（构造即固定，无并发写） |
| `MainRun` | `Wait(ctx context.Context) (MainRunResult, error)` | 阻塞等待主任务完成结算并释放主槽后返回完整 `MainRunResult`；仅当调用方自身 `ctx` 取消或超时且任务尚未结束时返回 `ctx.Err()`，不因等待方退出而隐式取消已接纳任务 |
| `Coordinator` | `StartCompaction(ctx context.Context, sess *session.Session, req CompactSessionRequest) (*Compaction, error)` | 持会话短操作资格同步核验模型并独占主槽启动空闲会话主动上下文压缩，返回 `*Compaction` 供调用方释放短操作资格后等待结果；与 `StartMainRun` 共用主槽严格互斥 |
| `Compaction` | `Wait(ctx context.Context) (CompactResult, error)` | 等待后台主动压缩完成并释放主槽；调用方 `ctx` 取消或超时时同步取消后台摘要请求并返回 `ctx.Err()` |
| `Coordinator` | `SessionStatus(sessionID string) SessionStatus` | 按 `sessionID` 从统一主槽返回会话当前运行状态轻量枚举（`SessionIdle` / `SessionRunning` / `SessionCompacting`），不拷贝统计或子代理列表 |
| `Coordinator` | `PendingApproval(sessionID string) (approval.PendingInfo, bool)` | 按 `sessionID` 核对当前活跃 `slotRun` 后委托 `ApprovalGate` 查询当前挂起的人工审批摘要（`SessionID`、`AgentID`、`RunID`、`CallID`、`ToolName`）；无活跃主任务或无挂起审批时返回 `false` |
| `Coordinator` | `ResolveApproval(ctx context.Context, decision approval.Decision) error` | 以主槽核对活跃 `slotRun` 的会话、主代理、RunID 与未停运状态后，委托 `ApprovalGate.Resolve` 执行一次性人工审批裁决 |
| `Coordinator` | `StopActive(sessionID string) bool` | 按 `sessionID` 直接取消当前活跃主任务或主动压缩并返回是否命中，不阻塞等待结算，免除调用方先查坐标再回传停止 |
| `Coordinator` | `StopRun(ctx context.Context, sessionID, agentID, runID string) error` | 按 `(sessionID, agentID, runID)` 精确命中当前活跃主任务或其下指定子代理并立即发出取消信号，不阻塞等待结算；未命中返回 `generic.not_found` |
| `Coordinator` | `StopSession(ctx context.Context, sessionID string) error` | 在会话关门并排空短操作后调用，向当前会话主槽（`slotRun` 或 `slotCompaction`）发出取消信号并等待主槽彻底释放 |
| `Coordinator` | `Shutdown(ctx context.Context) error` | 永久封闭准入，向全部活跃主槽发出取消并共享调用方退出预算等待所有主子任务与主动压缩收尾释放 |

> **包内私有（不对外暴露）**：`agentRun`、`loop`（含 `loopParams` / `turnResult`）与 `SubagentGroup` 均为 `backend/internal/core/run` 包内实现；`SubagentGroup` 对工具层实现 `tools.SubagentRuntime` 接口。

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/core/session`（消费已打开的 `*session.Session` / `*session.Agent`）、`backend/internal/context`、`backend/internal/modelcall`、`backend/internal/provider`（仅 `Request` / `ToolCall`）、`backend/internal/tools`、`backend/internal/core/run/{approval,toolexecution,hook}`、`backend/internal/platform`（ID 生成与单调秒表）。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`、`contract-validation`。

## 4. 核心数据结构与状态不变量

- **公开请求、句柄、状态枚举与终态结果**：
  - `SessionStatus` 字符串枚举定义会话运行期三态：`SessionIdle`（`"idle"`）、`SessionRunning`（`"running"`）、`SessionCompacting`（`"compacting"`），与持久化归档枚举 `core.SessionState` 正交分离。
  - `MainRunRequest` 包含 `Prompt string`、`Model core.ModelChoice`、`ExtraSystemPrompt string` 与可选 `OnEvent func(core.Event)`；`OnEvent` 为当次主任务专属事件回调，未传入时在入口归一化为空函数，调用方须确保 `OnEvent` 并发安全以承受只读工具并行段的多协程回调。
  - `MainRun` 持有不可变 `runID string`、终态信号 `done chan struct{}` 与单写者终态结果 `result MainRunResult`（经 `close(done)` 建立 happens-before 可见性，零锁读取）。
  - `MainRunResult` 包含 `RunID string`、`Outcome core.RunOutcome`、`Committed bool`、`FinalText string`、`Error *core.Failure`、`Stats core.RunStats`、`Totals core.AgentTotals` 与 `DurationMS int64`；`Committed == true` 标志 `run_summary` 已同步刷盘，`FinalText` 为主代理最后一轮落盘的 `assistant` 正文（末轮无文本块或空回复时为空串）。
  - `CompactSessionRequest`、`Compaction` 与 `CompactResult` 承载空闲主动压缩参数、等待句柄与前后估算 Token 统计。
- **单会话主槽与单一权威状态源不变量**：
  - `Coordinator.mu` 仅保护停运标记 `closed bool` 与按 `sessionID` 索引的主槽表 `slots map[string]*mainSlot`。
  - `mainSlot` 持 `ctx`、`cancel`、`done chan struct{}`、`kind`（`slotRun` / `slotCompaction`）、`sessionID`、`agentID`、`runID`（仅 `slotRun` 分配）、`sess`、`model`、`stopCause` 与 `run *agentRun`。
  - `StartMainRun` 与 `StartCompaction` 共用私有 `acquireMainSlot` 在 `Coordinator.mu` 下执行模型查表、停运检查与主槽互斥占用，冲突返回 `agent.executing`，模型未命中返回 `model.not_configured`。
  - 任何在 `StartMainRun` 成功返回后存续的 `slotRun` 均保证原始 `user` 消息已同步落盘、`slot.run` 非空且 `runID` 固定；主任务只有唯一正式运行路径与唯一终态出口，启动前失败直接作为 `StartMainRun` 的 `error` 返回。
  - 运行态真相全部收敛于内核持有方：会话运行态由 `Coordinator.SessionStatus` 提供，挂起审批由 `Coordinator.PendingApproval`（底层归属 `ApprovalGate`）提供，终态正文与结算统计由 `MainRun.Wait` 直接交付；消费方仅维护局部展示状态，不镜像运行期权威数据。
  - **先释槽再唤醒不变量**：`runMain` 与 `runCompaction` 退出时严格先调用 `c.release(slot)` 删除主槽并关闭 `slot.done`，再执行 `close(done)` 唤醒 `Wait`，保证调用方从 `Wait` 返回后立即发起下一次任务绝不误撞忙态。
- **按次注入的事件回调与来源归属不变量**：
  - `Coordinator`、`toolexecution.Executor` 与 `approval.Gate` 在装配期均不持有全局 `Emitter`；单次主任务的 `emit func(core.Event)` 在 `StartMainRun` 中由 `req.OnEvent` 绑定至 `*agentRun`，并在本次执行树内单向透传：
    - `agentRun` 自身发射 `run_started`、`agent_state_changed`、`model_request_started`（含自动压缩 `summary` 阶段，供渠道展示压缩进度）、`model_request_ended`、`run_ended` / `run_exited_uncommitted`；
    - 包内私有 `loop` 直接接收 `emit` 发射 `turn_started`、`turn_ended`、`text_delta`、`thinking_delta`、`tool_call`；
    - `toolexecution.BatchRequest` 随当轮批请求携带 `Emit` 发射 `tool_started`、`tool_result`；
    - `approval.Gate.ForRun(approval.RunContext)` 随当次主任务携带 `Emit` 发射 `tool_approval_required`、`tool_approval_resolved`；
    - `SubagentGroup` 继承所属主任务的 `emit`，每条事件按值携带各自 `(SessionID, AgentID, RunID, TurnID)`，消费方按 `AgentID` 过滤主/子输出。
  - 驱动内核控制流的强类型内部回调保持极简：`agentRun.recordTurn(turnResult)`（累加统计并维护最新答复正文）、`approval.RunContext.OnWaitingChanged(waiting bool)`（由主代理 `agentRun` 原子切换等待态并发射 `agent_state_changed`）以及 `modelcall.Stream` 的 `onDelta(Delta)`；`modelcall` 与 `hook.RunDispatcher` 保持零事件回调。
- **单次模型尝试收口与重试不变量**：
  - `agentRun` 通过单一私有方法调用 `modelcall.Retry(ctx, defaultRetryPolicy, attempt)` 统一承接 `iteration`（流式 `Stream`）、`summary`（非流式 `Complete`）与 `risk_review`（非流式 `Complete`）；
  - 每次 `attempt(attemptCtx, retryCount)` 严格按序执行：生成内部 `RequestID` -> `BeforeModelRequest` Hook -> 发射 `model_request_started(retryCount)` -> 调纯净 `modelClient.Complete` 或 `Stream` -> 失败时以独立 `commitTimeout`（30 秒）调 `Session.AppendHistory` 落盘 1 条 `core.ModelRequestError`（含 `Stage`、`Error`、`Partial`、`Timing`），主动中止/取消时落盘 1 条 `core.ModelRequestInterrupted`（含 `Stage`、`Partial`、`Timing`，已上报 `Usage` 仍经 `model_request_ended` 与 `RunStats` 计入统计）-> 发射 `model_request_ended(retryCount)` -> 锁外调用 `AfterModelRequest`；
  - `BeforeModelRequest` 返回非取消错误（`generic.internal_error`）或尝试记录写盘失败（升级为主错 `execution_storage_error`，原错误以 `%v` 附作诊断上下文写入 `praxis.log`）均为不可重试错误，`modelcall.Retry` 立即终止。
- **主/子同构单 Agent `agentRun`、`SubagentGroup` 与主子同生共死不变量**：
  - 主/子代理共用同一 `agentRun` 结构与私有 `loop`；审批门控仅归属主代理（子代理 `Authorizer == nil`）；
  - `SubagentGroup` 归单次主任务独占，持局部 `mu` 管理 `closed bool`、`slots map[string]*subagentSlot`、`active int`（严格 `<= 10`）、去重有序的 `reports` 队列与唤醒通道 `signal`；
  - 任一子代理 `ctx` 由所属主任务 `ctx` 派生；主任务在任意终态写入 `run_summary` 前必先调用 `SubagentGroup.CloseAndWait()`：置 `closed = true` 拒绝新派发 -> 锁外取消全部活跃子代理 -> 逐个 `<-slot.done` 等待彻底结算；保证主任务结束时活跃子代理数恒为 0。

## 5. 关键流程与并发/异常边界

### 主任务同步接纳与启动（`StartMainRun`）

1. 调用方持有 `sess.Acquire()` 短操作资格调用 `Coordinator.StartMainRun(ctx, sess, req)`。
2. `acquireMainSlot` 校验模型目录、检查 `ctx.Err()`、确认未停运且 `c.slots[sessionID] == nil`，分配 `runID` 并登记 `slotRun` 主槽。
3. 同步执行 `commitInput`（派生同时受外层 `ctx` 与 `slot.ctx` 取消约束的检查上下文）：
   - 执行 `Hooks.BeforeUserInput`，按 `contract-error-protocol` 区分输入拒收（`input.rejected` + 受控纯文本 `message`）、钩子故障（`generic.internal_error`）与取消/超时；
   - 调用 `sess.BeginInputCommit()` 裁定会话未关门，并在 `Coordinator.mu` 短锁下确认 `slot.stopCause == nil`；
   - 以独立 `commitTimeout`（30 秒）调用 `sess.AppendHistoryAndSync` 将原始 `user` 消息同步刷盘（失败或超时归类 `storage_error` / `execution_storage_error`）；
   - 上述任一步失败时立即调用 `c.release(slot)` 释放主槽并直接向调用方返回 `error`，不发射任何 Run 事件、不计次、不结算、不调用 `AfterUserInput` 或 `AfterRun`。
4. 原始 `user` 消息落盘成功后，在 `StartMainRun` 返回前同步构造绑定当次 `emit`、`SubagentGroup`、`ToolSet` 与 `*approval.RunGate` 的正式 `*agentRun`，在 `Coordinator.mu` 下登记 `slot.run = r`，创建 `*MainRun` 句柄并启动 `go c.runMain(slot, r, input, handle)`，立即返回 `handle, nil`；调用方随即释放 `sess.Acquire()` 短操作资格，再阻塞等待 `handle.Wait(ctx)`。

### 主任务后台执行与终态结算（`runMain` -> `agentRun.execute` -> `settle`）

1. `runMain` 发射 `core.RunStarted`，并以独立 `commitTimeout` 同步执行 `Hooks.AfterUserInput`。
2. `agentRun.execute` 先检查 `r.ctx.Err()`（若提交后立即被停止则跳过模型调用直接进入结算）；随后执行 `Hooks.BeforeRun`，经 `Session.ReadContextHistory` 与 `context.Build` 构造初始 `ModelContext`，委托同包私有 `loop.execute(r.ctx, modelCtx, params, r.recordTurn)` 驱动多轮 ReAct（详见 [loop.md](./loop.md)）；`r.recordTurn` 原子累加 `stats` 并更新 `finalText`（主代理每次 `assistant` 落盘均按本轮正文覆盖 `finalText`，子代理保留最近一次非空阶段正文作终态汇报备选）。
3. 离开循环后，主任务先执行 `SubagentGroup.CloseAndWait()` 收尾全部子代理，再进入唯一终态出口 `settle(err)`：
   - 计算终态 `Outcome`（`completed` / `interrupted` / `failed`）与受控 `core.Failure`（存储错误优先于取消）；
   - 以独立 `commitTimeout` 调用 `Session.AppendHistoryAndSync` 写入 `run_summary`：写盘成功时执行 `agent.RecordSettlement` 并发射 `core.RunEnded`（`Committed = true`）；写盘失败时不虚增累计，置 `Committed = false`、`Outcome = failed`、`Error = execution_storage_error` 并发射 `core.RunExitedUncommitted`；
   - 以独立 `commitTimeout` 调用 `Hooks.AfterRun` 交付终态与已确认累计（错误仅记诊断日志），返回 `MainRunResult`。
4. `runMain` 写入 `handle.result`，并在 `defer` 中严格按 `c.release(slot)` -> `close(handle.done)` 顺序释放主槽并唤醒 `MainRun.Wait`。

### 空闲主动上下文压缩（`StartCompaction` -> `Compaction.Wait`）

1. 在持有 `sess.Acquire()` 短操作资格时通过 `acquireMainSlot(..., slotCompaction)` 核验配置模型并独占主槽，立即返回 `*Compaction` 供调用方释放短操作资格后再调用 `Wait(ctx)`；后台退出严格先 `c.release(slot)` 再 `close(done)`；压缩期间 `SessionStatus(sessionID)` 返回 `SessionCompacting`，渠道侧在发起压缩后即可实时推送压缩进度并在 `Wait` 返回后收尾。
2. 后台经 `Session.ReadContextHistory`、`context.Build` 与只读工具目录视图 `tools.DescribeToolSet` 调用 `Compressor.Compact`；每次摘要请求以 `summaryTimeout`（2 分钟）与 `modelcall.Retry(defaultRetryPolicy)` 调用非流式 `ModelClient.Complete`，跨全部摘要分片与重试精确累加 `Attempts` 与 `TotalUsage`；全程仅走压缩前后 Hook，不分配 `RunID`，不发射运行期流事件，也不写 `run_summary` 或模型尝试记录。
3. 无可压缩新消息（`Changed == false`）直接返回前后估算 Token 且不写盘；否则确认主槽未取消后以独立 `commitTimeout` 同步刷盘摘要条目并经 `primary.RecordTotals` 原子刷新累计（保留原 `lastOutcome`）。调用方 `ctx` 取消归 `context.Canceled`，`StopActive` / `StopSession` / `Shutdown` 取消归 `execution_cancelled`，摘要超时归 `execution_timeout`（stage 为 summary），读写失败归 `execution_storage_error`。

### 主子协作、并发与锁边界

- **主子工具协作（`SubagentGroup` 实现 `tools.SubagentRuntime`）**：
  - `ListSubagents` 与 `ListSubagentDefinitions` 返回只读快照；
  - `StartSubagent` 校验未封组、配额未满、目标定义合法且 `allowedTools` 经 `ToolSet.ValidateDelegation` 确认属主代理授权的只读免审批可委派子集 -> 预占配额、向 `Session.RegisterSubagent` 登记子代理、发 `subagent_started` 后以主任务派生 `ctx` 与同一 `emit` 启动子任务（子任务不触发用户输入 Hook）；
  - `WaitSubagents` 监听 `ctx`（单次等待超时仅返回 `timed_out`，不取消子代理）与 `signal` 返回去重后的阶段性与终态汇报；`ReportToMain` 写入阶段进展并唤醒；`CancelSubagent` 仅取消目标活跃子代理。
- **并发与锁边界**：
  - `Coordinator.mu` 与 `SubagentGroup.mu` 只保护极短内存状态切换，严禁持锁执行磁盘 I/O、模型请求、等待 `slot.done`、执行 Hook 或调用 `OnEvent`；固定锁序 `Coordinator.mu -> SubagentGroup.mu`，且不与 `Session.mu` 嵌套。
  - `StartMainRun` 同步提交期间持有 `sess.Acquire()` 短操作资格，`Session.Close` 先排空短操作再回调 `Coordinator.StopSession`，故 `StopSession` 遇到的全部主槽均已完成提交并可直接取消等待释放；`Shutdown` 置 `closed = true` 后对所有活跃主槽（含正在 `StartMainRun` 中执行 `BeforeUserInput` 的槽）立即发出取消并共享退出预算等待 `<-slot.done`。
  - `StopActive` 命中 `slotRun` 时以用户手动停止取消（归类 `request_canceled`），命中 `slotCompaction` 时以生命周期取消立即中止摘要（归类 `execution_cancelled`）；`StopRun` 精确绑定 `(sessionID, agentID, runID)`，将用户对主/子代理的定向停止映射为 `request_canceled`，将级联取消、会话关闭或应用退出映射为 `execution_cancelled`；回合中途中断必先闭合 `turn_ended` 并回调 `recordTurn` 记账，再进入结算。

## 6. 代码落点

- 根路径：`backend/internal/core/run/`（下设独立子包 `approval/`、`toolexecution/`、`hook/`；具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（同步输入提交与 `*MainRun` / `*Compaction` 对称句柄）**：常驻服务场景下用户输入落盘为本地低延迟 I/O 且调用方本就需等待任务结果，在 `StartMainRun` 返回前同步完成输入检查与写盘使启动失败直接以 `error` 返回，返回后的 `*MainRun` 与 `*Compaction` 共享“同步占槽启动 -> 释放短操作资格 -> `Wait` 获取完整终态结果”的统一契约；前提是 `BeforeUserInput` Hook 保持轻量可控且响应 `ctx` 取消。
- **取舍 2（按次注入 `OnEvent` 回调，主调度器零全局事件总线）**：单次主任务的实时事件回调随 `MainRunRequest` 传入并在执行树内单向透传（`agentRun` -> `loop` / `RunGate` / `toolBatch` / `SubagentGroup`），使事件直接归属到发起本次任务的局部展示作用域；前提是调用方传入的 `OnEvent` 必须并发安全以承受只读工具并行段的多协程回调。
- **取舍 3（窄接口按职责拆分，拒绝大聚合快照）**：`Coordinator` 作为唯一权威状态源，按真实消费意图拆分出轻量 `SessionStatus`（三态枚举）、`PendingApproval`（审批单摘要）与 `StopActive`（直连取消），不对外拼接跨职责聚合快照对象，既免除调用方影子状态，又保持读取零冗余拷贝。
- **取舍 4（单次模型尝试收口为 `agentRun` 私有方法 + `modelcall.Retry` 组合）**：`iteration`、`summary` 与 `risk_review` 三类调用共用同一份内部重试与落盘闭包，保持 `modelcall` 纯净无业务耦合，同时避免冗余装饰器与阶段分发层。
