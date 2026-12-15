---
id: design-run
layer: module
access: read-only
covers: [REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-config, design-session, design-context, design-modelcall, design-tools, design-approval, design-toolexecution, design-hook]
read_when: 开发或修改纯运行期执行调度 Coordinator、主/子同构 Run 与运行期事件来源归属、模型尝试重试落盘、终态结算或 SubagentGroup 汇报与同生共死收尾时读取。
---

# 任务运行与调度（`run`）设计

## 1. 职责与非职责

- **负责**：
  - Coordinator 唯一拥有从 submitting 到收尾完成的主槽、任务取消和审批路由。接纳阶段负责只读输入检查、同步提交用户消息、启动正式 Run 或报告未启动。
  - 正式 `Run` 绑定事件来源 `core.EventSource`、维护计时和用量、驱动 Hook、构建初始上下文与冻结工具集、执行同包私有 ReAct 循环（详见 [loop.md](./loop.md)）并同步结算主子任务。
  - 在 `Run` 内部通过统一私有方法结合 `modelcall.Retry` 驱动 `iteration`（流式 `Stream`）、`summary`（非流式 `Complete`）与 `risk_review`（非流式 `Complete`）三类模型调用，集中承担单次尝试的 `Before/AfterModelRequest` 钩子、`model_request_started`/`model_request_ended` 发射与失败/中止尝试的 `ModelRequestError` / `ModelRequestInterrupted` 落盘，保持 `modelcall` 彻底纯净。
  - 管理绑定到当次主 Run 生命周期的 `SubagentGroup`：托管本次主 Run 的 `subagents` map、单会话并发配额上限（默认 10）、去重有序的子代理汇报队列（供 `report_to_main` 与终态回流写入、`wait_subagent` 消费）以及主子严格同生共死级联收尾。
- **不负责**：
  - 不负责项目或会话注册、打开、关闭、历史分页、SQLite 元数据或标题生成。仅消费已取得准入的具体 Session。
  - 不负责 `B1` 外部入参校验、模型底层协议编解码、上下文压缩算法、对外宿主事件 JSON 投影或具体工具实现（分别归属 `sdk`、`provider`、`context`、`wails`/`sdk` 与 `tools`）。
  - 不允许脱离主 Run 的后台孤儿子代理，不支持运行中向子代理追加指令（需调整方向时取消并重新委派），也不在会话空闲时被迟到子报告自动唤醒新主 Run。

## 2. 对外接口

> 纯净无状态单 Agent ReAct 多轮循环与每轮记账回调子设计详见同目录 [loop.md](./loop.md)（`design-run-loop`）。

### 构造与装配依赖

- `NewCoordinator(deps CoordinatorDependencies) *Coordinator`
  - 注入依赖：`Config *config.Config`（启动期只读不可变配置）、`Registry *tools.ToolRegistry`、`ModelClient modelcall.Client`（纯净单次模型请求器）、`Compressor *context.Compressor`（上下文压缩器）、`Executor *toolexecution.Executor`（工具批执行器）、`ApprovalGate *approval.Gate`（主代理审批门控，已注入 `Emitter`）、`Hooks *hook.Dispatcher` 与 `Emitter func(core.Event)`（跨会话共享的事件发射出口）；模型默认重试策略（最多 8 次、总超时 10 分钟、阶梯退避）、提交/摘要超时、最大轮次（100）与并发子代理上限（10）均内聚为 `run` 包内常量，运行期诊断日志直接经进程默认 `slog` 写入 `praxis.log`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Coordinator` | `StartMainRun(ctx, sess *session.Session, req StartMainRunRequest) (SubmitResult, error)` | 同步冻结配置、占槽、创建任务 Context 与 RunID；异步处理，回执仅 RunID |
| `Coordinator` | `StartCompaction(ctx, sess *session.Session, req CompactSessionRequest) (*CompactionOp, error)` | 同步核验模型并独占主槽启动空闲会话主动上下文压缩，返回 `CompactionOp` 供 SDK 释放会话短操作资格后等待结果；与主 Run 互斥且受 `StopSession` / `Shutdown` 取消收敛 |
| `CompactionOp` | `Wait(ctx) (CompactResult, error)` | 等待后台主动压缩完成并释放主槽；调用方 `ctx` 取消或超时时同步取消后台摘要请求并返回 `ctx.Err()` |
| `Coordinator` | `StopRun(ctx, projectID, sessionID, agentID, runID) error` | 精确命中该次提交、主 Run 或子 Run，只请求停止，不等待结算 |
| `Coordinator` | `StopSession(ctx, projectID, sessionID) error` | 关门后等待正在执行的输入检查自然结束；已进入写入或运行则请求停止，等主槽释放 |
| `Coordinator` | `ResolveApproval(ctx, decision) error` | 以主槽核对项目、会话、主代理及 Run，再将内部 Decision 交给审批门按调用 ID 裁决 |
| `Coordinator` | `ActiveSnapshot(projectID, sessionID) RuntimeSnapshot` | 提交期无虚构开始时间，运行期含实时状态、开始时间和统计 |
| `Coordinator` | `Shutdown(ctx) error` | 永久关停准入，取消所有提交及运行，等主子任务退出 |

> **包内私有（不对外暴露）**：`Run`、`loop`（含 `loopParams` / `turnResult`）与 `SubagentGroup` 均为 `backend/internal/core/run` 包内实现；`SubagentGroup` 对工具层实现 `tools.SubagentRuntime` 接口。

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/config`、`backend/internal/core/session`（消费已打开的 `*session.Session` / `*session.Agent`）、`backend/internal/context`、`backend/internal/modelcall`、`backend/internal/tools`、`backend/internal/core/run/{approval,toolexecution,hook}`、`backend/internal/platform`（生成内部 `RequestID`）。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`、`contract-validation`。

## 4. 核心数据结构与状态不变量

- `Coordinator.mu` 只保护停运标记和按全局唯一 SessionID 定位的主任务槽（`mainSlot`）。`mainSlot` 显式持有操作类型枚举 `kind`（`slotRun` / `slotCompaction`）、`projectID`、`sessionID`、`agentID`、`runID`（仅 `slotRun` 分配）、原会话引用、冻结模型配置、任务上下文及完成信号；`StartMainRun` 与 `StartCompaction` 共用私有辅助方法 `acquireMainSlot` 执行模型查询、停运/占槽互斥与登记，`hook.UserInput` 仅在正式主 Run 提交链路构造。运行请求和快照类型属于本包。`slotRun` 提交期、`slotCompaction` 与正式 Run 共用同一独占权，不提前构造运行计时或统计；`slotCompaction` 不分配 `runID`，`ActiveSnapshot` 返回空快照且 `StopRun` 不命中，但受 `StopSession` 与 `Shutdown` 立即取消并等待主槽释放。
- SDK 已完成 B1。持有短操作资格时，Coordinator 同步检查停运、模型与档位和主槽，冲突返回 `agent.executing`，无可用选择为 `model.not_configured`。生成 RunID 并登记成功后才交付回执；占槽前拒绝不发任务事件。工作由应用托管，不继承返回即失效的请求 Context。
- 没有正式运行时由 Coordinator 发 `run_not_started`；正式运行后只走 `run_ended` 或 `run_exited_uncommitted`。所有出口最终释放同一槽，已结束任务的停止意图不得命中新的槽。
- **内部业务回调与运行期事件来源归属不变量**：
  - `Coordinator`、`toolexecution.Executor` 与 `approval.Gate` 在装配期统一注入进程级只读 `Emitter func(core.Event)`，包内私有 `loop` 直接复用同一 `Emitter`；运行期各层仅按值传递不可变 `core.EventSource`（`Run` 绑定 `(ProjectID, SessionID, AgentID, RunID)`，`loop` 按轮在值副本上补齐 `TurnID` 并透传至 `toolexecution` 与 `approval`）；`modelcall` 与通用 `hook.Dispatcher` 保持零 `Emitter`。
  - **对内真正驱动业务状态与控制流的通知使用极简强类型 Callback**：
    - `Run.recordTurn(turnResult)` 函数回调：累加 `Run.stats` 并维护最新答复正文（主代理取最后一轮答复，子代理保留最近一次可读阶段成果）；
    - `approval` 的 `OnWaitingChanged(waiting bool)`：由主代理 `Run` 自己原子切换 `Run.status`（`waiting` <-> `executing`）并发射 `agent_state_changed`；
    - `modelcall.Stream` 的 `onDelta(Delta)`：流式增量消费。
  - **全部运行期事件携带统一 `core.EventSource` 直发 `Emitter`**：对外传输协议裁剪与 JSON 投影隔离在 `sdk/events.go` 与 `wails/bindings/events.go` 边界。
- **单次模型尝试收口与重试不变量**：
  - `Run` 通过单一私有方法调用 `modelcall.Retry(ctx, defaultRetryPolicy, attempt)` 统一承接 `iteration`（`Stream`）、`summary`（`Complete`）与 `risk_review`（`Complete`）；
  - 每次 `attempt(attemptCtx, retryCount)` 严格按序执行：生成内部 `RequestID` -> `BeforeModelRequest` Hook -> 发射 `model_request_started(retryCount)` -> 调纯净 `modelClient.Complete` 或 `Stream` -> 失败时以独立提交超时（30 秒）调 `Session.AppendHistory` 落盘 1 条 `core.ModelRequestError`（含 `Stage`、`Error`、`Partial`、`Timing`），主动中止/取消时落盘 1 条 `core.ModelRequestInterrupted`（含 `Stage`、`Partial`、`Timing`，不含 `Failure`；任何已上报 `Usage` 仍经 `model_request_ended` 与 `RunStats` 计入统计，并由 `Session` 推 `history_appended`）-> 发射 `model_request_ended(retryCount)` -> 锁外调用 `AfterModelRequest`；
  - 若 `BeforeModelRequest` 返回非取消错误（`generic.internal_error`）或 `ModelRequestError`/`ModelRequestInterrupted` 写盘失败（以 `execution_storage_error` 为唯一主错经 `%w` 返回，原错误以 `%v` 附作诊断上下文写入 `praxis.log`，不污染 `errors.Is` 取消分支），因均为不可重试错误，`modelcall.Retry` 自动立即终止且绝不重试。
- **主/子同构纯单 Agent `Run` 与审批归属不变量**：
  - `Run` 持有本次执行绑定依赖与冻结快照（`ID`、`Session`、`Agent`、`Model`、`SystemPrompt`、`Tools *tools.ToolSet`、`Authorizer toolexecution.Authorizer`）、无锁实时运行态（`waiting atomic.Bool`、`stats atomic.Pointer[core.RunStats]` 配合单调 `Span` 秒表）与生命周期控制（`ctx`）；
  - **审批完全归属主代理 `Run`**：仅主代理在构造 `Run` 时通过 `approval.Gate.ForRun(...)` 绑定 `*approval.RunGate` 作为 `Authorizer`，并注入绑定 `stage: "risk_review"` 的非流式 `CompleteReview` 与 `OnWaitingChanged`；子代理 `Authorizer == nil`；`loop` 仅透传 `toolexecution.Authorizer` 接口，零 `approval` 包依赖；
  - `Run` 不缓存跨任务的上下文和历史偏移；主用户正文由本轮任务保留，按值交给审批门和终态观察者，退出即释放。
- **`SubagentGroup`（绑定当次主 Run 的子代理调度与汇报唯一所有者）**：
  - 仅归单次主 Run 所有，持局部 `mu` 管理：`closed bool`、`slots map[string]*subagentSlot`（活跃与已结束子代理）、`active int`（严格 `<= 10`）、去重有序的 `reports` 队列与唤醒通道 `signal`（无子代理指令队列）。
- **主子严格同生共死不变量**：
  - 任一子代理 `ctx` 由所属主 Run `ctx` 派生；主 Run 任何路径结算写入 `run_summary` 前必先调用 `SubagentGroup.CloseAndWait()`：置 `closed = true` 拒绝新派发 -> 锁外取消全部活跃子代理 -> 逐个 `<-slot.done` 等待彻底落盘结算；保证主 Run 进入任意终态时活跃子代理数恒为 0。

## 5. 关键流程与并发/异常边界

### 从提交到正式运行

1. 占槽后异步调用 `BeforeUserInput`。只有主用户消息走该检查。按 `contract-error-protocol` 区分拒绝、故障、外层任务取消或超时。首错、任务取消或超时、关闭拒绝进入提交点、输入写入失败均以 `run_not_started` 终止；不发开始事件、不结算、不计次、不调后置输入或运行 Hook。
2. **取消与关门**：普通关闭或删除遇到正在执行的输入检查，等它自然返回；不强杀 Hook。`BeginInputCommit` 在 Session 锁下决定关门与写入先后；取得资格后，在主槽短锁下检查取消并标记进入写入，StopRun 与此步骤互斥。任一步未通过都不写。停运回调即使遇到尚未标记写入的任务也必须登记停止意图并等待，不能只扫描正式 Run。应用停运可直接取消输入检查。两把锁不嵌套，均不跨 I/O。
3. 以独立提交超时（30 秒）提交原始 `user` 消息，`Session.AppendHistoryAndSync` 成功才跨越分界线。写入中只记录停止意图，不撤销写入。成功后发 `history_appended(user)`，确定正式开始时间并发出 `run_started`。失败走未启动出口，不发布假消息。
4. 同步 `AfterUserInput`。若写入中已请求停止，直接中断结算，禁止请求模型；否则执行 `BeforeRun`。拦截时保留原文并按失败结算；不重复追加用户消息。子任务使用 `directive`，不触发两个用户输入 Hook，仍需独立执行与收尾。

### 执行与结算

1. 正式 Run 以 `Session.ReadContextHistory` 与 `context.Build` 取得初始上下文，绑定冻结配置、工具集、模型调用与回调。
2. 构造私有 `loopParams`（注入绑定好阶段的 `completeSummary`、`streamIteration` 以及 `source`、`tools`、`authorizer`）并委托同包私有 `loop.execute(ctx, modelCtx, params, r.recordTurn)` 驱动多轮 ReAct；各层经共享 `Emitter` 与值传递的 `core.EventSource` 直接投递事件，主代理审批等待经 `OnWaitingChanged` 切换 `Run.waiting`，每轮结束经 `r.recordTurn` 原子累加 `result.stats` 至 `Run.stats`（主代理保存最终答复文本用于终态观察，子代理同时记录最新非空 `assistantMessage` 正文作终态汇报备选）；
3. 主任务任意正式终态先 `SubagentGroup.CloseAndWait()`，确保子任务全部退出。各 Agent 在独立提交上下文写 `run_summary`；成功才 `agent.RecordSettlement` 并发出 `run_ended`，否则发 `run_exited_uncommitted`，不虚增累计。
4. 调用 `AfterRun` 交付终态与结算确认信息（同次用户正文、最终答复及已确认累计），错误仅记诊断。释放主槽并通知等待者，不能在 Hook 结束前接纳下一次提交。非正常进程退出由冷开恢复，不自动重跑。

### 空闲主动上下文压缩（`StartCompaction`）

1. 在持有会话短操作资格时通过 `acquireMainSlot(..., slotCompaction)` 核验配置模型（未命中返回无参 `model.not_configured`）并独占主槽（与主 Run 互斥，冲突返回 `agent.executing`），立即返回 `*CompactionOp` 供 SDK 释放短操作资格再等待；后台退出时严格先释放主槽再关闭 `op.done`，确保返回后新提交不会误撞忙态。
2. 后台经 `Session.ReadContextHistory` 与 `context.Build` 组装主代理活跃上下文，通过 `tools.DescribeToolSet(Registry.ToolsForRole(core.AgentRolePrimary), tools.SubagentDescriptors(core.AgentRolePrimary))` 构建不含执行句柄的只读工具目录视图并填充估算必需字段，直接调用 `CoordinatorDependencies.Compressor.Compact` 执行压缩：全程仅走 `BeforeCompression` / `AfterCompression` 压缩 Hook（`RunID` 为空），不伪造 `RunID`，不触发用户输入/Run/模型 Hook，不发射运行期流事件或写入 `run_summary`、`ModelRequestError` / `ModelRequestInterrupted`。
3. 每次摘要请求均以 `summaryTimeout` 与 `modelcall.Retry(defaultRetryPolicy)` 调用非流式 `ModelClient.Complete`，跨全部摘要分片与重试精确累加 `Attempts` 与 `TotalUsage`；若主槽未取消而摘要阶段超时，以独立根因包装为 `execution_timeout`（`stage: "summary"`）。
4. 若无可压缩新消息（`Changed == false`）直接返回前后估算 Token 且不写盘；否则在确认主槽未取消后，清空独立 `Summary.Usage` 并写入 `Summary.Compaction = &CompactionStats{ ModelRequests: attempts, Usage: usage }`，使用独立 `commitTimeout` 调用 `Session.AppendHistoryAndSync(commitCtx, primary, "", summaryEntry)` 同步刷盘（推送不带 `runId` 的 `history_appended`），成功后基于 `primary.Totals()` 调用 `AddModelUsage(attempts, usage)` 并经 `primary.RecordTotals` 原子刷新内存累计、保留原 `lastOutcome`。
5. 取消归类区分调用方取消与生命周期取消：`CompactionOp.Wait` 因调用方 `ctx` 结束取消后台时归 `context.Canceled`（由 SDK 映射为 `request_canceled` / `request_timeout`），由 `StopSession` / `Shutdown` 触发的取消归 `execution_cancelled`；历史读盘或同步刷盘失败归 `execution_storage_error`。

- **主子工具协作（`SubagentGroup` 实现收窄后的 `tools.SubagentRuntime`）**：
  - `ListSubagents() []tools.SubagentInfo` 拷贝 `slots` 快照；`ListSubagentDefinitions() []tools.SubagentDefinition` 从冻结配置过滤非 `primary` 定义；
  - `StartSubagent(ctx, callID, assignment) (tools.SubagentStartedResult, error)` 校验未关组、配额未满、目标定义合法且 `allowedTools` 经 `ToolSet.ValidateDelegation`（返回 `([]tools.Tool, *tools.CallError)`）确认属于主代理授权的只读免审批可委派子集 -> 预占配额、向 `Session.RegisterSubagent` 登记统一 `*session.Agent`、发 `subagent_started` 后启子 Run；
  - `WaitSubagents(ctx, agentIDs, waitAll) ([]tools.SubagentReport, error)` 响应 `ctx`（30s 超时仅返回 `timed_out`，不取消子代理）与 `signal`，返回去重后的阶段性与终态汇报；`ReportToMain(ctx, agentID, runID, text) error` 将子代理阶段性进展推入 `reports` 并唤醒 `signal`；`CancelSubagent(agentID) bool` 仅取消目标活跃子 Run 并返回是否命中。
- **并发与锁边界**：`Coordinator.mu`、`SubagentGroup.mu` 只保护极短纯内存切换，严禁持锁调用模型、等待子报告/`done` 或发射事件；固定锁序 `Coordinator.mu -> SubagentGroup.mu`；共享 `Emitter` 并发安全，支持只读并发工具段并发调用。
- **失败与取消边界**：`ctx` 取消归类 `interrupted`，故障归类 `failed` 并附稳定 `core.Failure`；回合中途中断必先投递 `turn_ended` 并回调 `recordTurn` 记账，再进入结算。

## 6. 代码落点

- 根路径：`backend/internal/core/run/`（下设独立子包 `approval/`、`toolexecution/`、`hook/`；具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`Coordinator` 彻底剥离会话开关与历史加载，只做纯运行期调度）**：零 SQLite 依赖，与 `internal/core/session` 清晰分工，避免上帝对象与双层透传。
- **取舍 2（极简业务 Callback + 构造期注入共享 `Emitter` 与值传递 `core.EventSource`）**：仅在真正影响内核状态/控制流的节点设回调（`recordTurn`、`OnWaitingChanged`、`onDelta`）；运行期事件出口在构造期一次性注入各无状态协作组件，运行期只传递轻量的 `core.EventSource` 值对象，既免除逐层闭包透传与重复 Observer 转发层，又将对外 JSON 投影严格隔离在 `sdk`/`wails` 边界。
- **取舍 3（单次模型尝试 Hook/事件/失败落盘收口为 `Run` 私有方法 + `modelcall.Retry` 函数组合）**：三类模型场景（`StreamIteration`、`CompleteSummary`、`CompleteReview`）共用同一份 `Run` 内部重试闭包，既保持 `modelcall` 零业务耦合，又免去多余的装饰器结构体与阶段字符串透传。
