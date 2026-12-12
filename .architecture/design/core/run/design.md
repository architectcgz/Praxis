---
id: design-run
layer: module
access: read-only
covers: [REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-config, design-session, design-context, design-modelcall, design-tools, design-approval, design-toolexecution, design-hook]
read_when: 开发或修改纯运行期执行调度 Coordinator、主/子同构 Run 与运行期事件统一收口、模型尝试重试落盘、终态结算或 SubagentGroup 汇报与同生共死收尾时读取。
---

# 任务运行与调度（`run`）设计

## 1. 职责与非职责

- **负责**：
  - 提供纯运行期执行协调中心 `Coordinator`：持有启动期只读不可变 `*config.Config`、管理单会话主 Run 独占槽与停止路由、主代理人工审批裁决转发以及全进程有序停止。
  - 实现主代理与子代理 **100% 同构的单 Agent 执行实体 `Run`**（纯净 ReAct 多轮循环详见同目录 [loop.md](./loop.md)）：作为**运行子系统唯一的全局 `Emitter` 持有者与运行期事件统一收口**，维护无锁实时状态与消耗统计、驱动 `BeforeRun`/`AfterRun` 钩子、落盘本轮初始输入并调用 `context.Build` 构建初始 `ModelContext`、冻结本次 Run 授权工具集 `*tools.ToolSet`（主代理额外绑定 `approval.RunGate` 与 `OnWaitingChanged` 状态回调，子代理 `Authorizer == nil`）、实现单方法 `LoopCallback.OnTurnEnded` 累加统计并记录子代理正文，以及负责终态 `run_summary` 同步刷盘结算（含 `run_exited_uncommitted` 诚实退出）。
  - 在 `Run` 内部通过统一私有方法结合 `modelcall.Retry` 驱动 `iteration`（流式 `Stream`）、`summary`（非流式 `Complete`）与 `risk_review`（非流式 `Complete`）三类模型调用，集中承担单次尝试的 `Before/AfterModelRequest` 钩子、`model_request_started`/`model_request_ended` 发射与失败/中止尝试的 `ModelRequestError` / `ModelRequestInterrupted` 落盘，保持 `modelcall` 彻底纯净，且 `Loop`、`toolexecution`、`approval` 构造期全部零 `Emitter`。
  - 管理绑定到当次主 Run 生命周期的 `SubagentGroup`：托管本次主 Run 的 `subagents` map、单会话并发配额上限（默认 10）、去重有序的子代理汇报队列（供 `report_to_main` 与终态回流写入、`wait_subagent` 消费）以及主子严格同生共死级联收尾。
- **不负责**：
  - **不负责会话的创建、打开、关闭、删除、历史分页或 SQLite 元数据管理**（全部归属 `backend/internal/core/session/`，`run` 零 SQLite 依赖）。
  - 不负责 `B1` 外部入参校验、模型底层协议编解码、上下文压缩算法、对外宿主事件 JSON 投影或具体工具实现（分别归属 `sdk`、`provider`、`context`、`wails`/`sdk` 与 `tools`）。
  - 不允许脱离主 Run 的后台孤儿子代理，不支持运行中向子代理追加指令（需调整方向时取消并重新委派），也不在会话空闲时被迟到子报告自动唤醒新主 Run。

## 2. 对外接口

> 纯净无状态单 Agent ReAct 多轮循环与 `LoopCallback.OnTurnEnded` 子设计详见同目录 [loop.md](./loop.md)（`design-run-loop`）。

### 构造与装配依赖

- `NewCoordinator(deps CoordinatorDependencies) *Coordinator`
  - 注入依赖：`Config *config.Config`（启动期只读不可变配置）、`Registry *tools.ToolRegistry`、`ModelClient modelcall.Client`（纯净单次模型请求器）、`RetryPolicy modelcall.RetryPolicy`（通用重试策略）、`Loop *Loop`（同包构造期零 `Emitter` ReAct 循环驱动器，内部已注入 `context.BudgetPolicy`、`*context.Compressor` 与 `*toolexecution.Executor`）、`ApprovalGate *approval.Gate`（构造期零 `Emitter` 主代理审批门控）、`Hooks *hook.Dispatcher`、`Emitter`（运行子系统唯一全局事件发射出口）、`CommitTimeout`（运行期诊断日志直接经进程默认 `slog` 写入 `praxis.log`）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Coordinator` | `StartMainRun(ctx, sess *session.Session, req StartMainRunRequest) (StartMainRunResult, error)` | 持 `slotsMu` 核验未停运、所选模型/推理档位有效且单会话主槽空闲，冻结执行快照、登记主 `Run` 与专属 `SubagentGroup` 并异步启动，立即返回 `{ RunID, StartedAt }` |
| `Coordinator` | `StopRun(ctx, sessionID, agentID, runID) error` | 按精确归属取消活动主 Run 或指定活跃子代理（只触发取消，不阻塞等待落盘） |
| `Coordinator` | `StopSession(ctx, sessionID) error` | 取消该会话活动主 Run（自动级联停全部子代理）并同步等待主/子彻底结算退出；供 `session.Service` 关闭/删除调用 |
| `Coordinator` | `ResolveApproval(ctx, decision approval.Decision) error` | 将主代理人工批准/拒绝裁决转发至 `approval.Gate` |
| `Coordinator` | `ActiveSnapshot(sessionID) RuntimeSnapshot` | 聚合该会话当前活动主 Run 及活跃子代理的实时状态与 `RunStats`，无活动 Run 返回空态 |
| `Coordinator` | `CurrentConfig() *config.Config` | 无锁只读返回启动期加载的不可变 `*config.Config` |
| `Coordinator` | `Shutdown(ctx) error` | 关闭新 Run 准入、取消全进程所有活动主 Run 并等待全部主/子 Run 结算完成（应用退出时先于 `session.Service.CloseAll` 调用） |

> **包内私有（不对外暴露）**：`Run`、`Loop` 与 `SubagentGroup` 均为 `backend/internal/core/run` 包内实现；`SubagentGroup` 对工具层实现 `tools.SubagentRuntime` 接口。

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/config`、`backend/internal/core/session`（消费已打开的 `*session.Session` / `*session.Agent`）、`backend/internal/context`、`backend/internal/modelcall`、`backend/internal/tools`、`backend/internal/core/run/{approval,toolexecution,hook}`、`backend/internal/platform`（生成内部 `RequestID`）。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`、`contract-validation`。

## 4. 核心数据结构与状态不变量

- **主 Run 独占准入与不可变配置不变量**：`Coordinator` 持有启动期冻结的只读 `*config.Config`（零锁共享）与 `slotsMu sync.Mutex`（保护 `shuttingDown bool` 与 `slots map[string]*mainRunSlot`）；`StartMainRun` 在 `slotsMu` 内确认未停运、所选模型/推理档位有效且目标 `sessionID` 主槽空闲后占位并启动，否则返回 `agent.executing` 或 `model.not_configured`。
- **内部业务回调与运行期事件统一收口不变量**：
  - 全运行子系统中**仅 `Run` 持有全局 `Emitter`**，对外提供唯一绑定了 `(SessionID, AgentID, RunID)` 的并发安全发射函数 `r.emit(turnID string, payload core.EventPayload)`；`NewLoop`、`NewExecutor`、`NewGate`、`modelcall`、`hook` 构造期全部零 `Emitter`；
  - **对内真正驱动业务状态与控制流的通知使用极简强类型 Callback**：
    - `LoopCallback.OnTurnEnded(ctx, TurnResult) error`：累加 `Run.stats`、记录子代理最新正文并在失败时中止循环；
    - `approval` 的 `OnWaitingChanged(waiting bool)`：由主代理 `Run` 自己原子切换 `Run.status`（`waiting` <-> `executing`）并经 `r.emit` 发射 `agent_state_changed`；
    - `modelcall.Stream` 的 `onDelta(Delta)`：流式增量消费。
  - **全部运行期进度事件统一汇流经 `r.emit` 发射**：`run_*`、`subagent_*`、`agent_state_changed`、`model_request_*`（`Run` 模型尝试闭包）、`turn_*` 与流增量（`Loop`）、`tool_started`/`tool_result`（`toolexecution`）、`tool_approval_required`/`resolved`（`approval`）均自动补齐 `EventSource` 后统一发出；对外传输协议裁剪与 JSON 投影隔离在 `sdk/events.go` 与 `wails/bindings/events.go` 边界。
- **单次模型尝试收口与重试不变量**：
  - `Run` 通过单一私有方法调用 `modelcall.Retry(ctx, r.retryPolicy, attempt)` 统一承接 `iteration`（`Stream`）、`summary`（`Complete`）与 `risk_review`（`Complete`）；
  - 每次 `attempt(attemptCtx, retryCount)` 严格按序执行：生成内部 `RequestID` -> `BeforeModelRequest` Hook -> 经 `r.emit` 发射 `model_request_started(retryCount)` -> 调纯净 `modelClient.Complete` 或 `Stream` -> 失败时以 `CommitTimeout` 调 `Session.AppendHistory` 落盘 1 条 `core.ModelRequestError`（含 `Stage`、`Error`、`Partial`、`Timing`），主动中止/取消时落盘 1 条 `core.ModelRequestInterrupted`（含 `Stage`、`Partial`、`Timing`，不含 `Failure`；任何已上报 `Usage` 仍经 `model_request_ended` 与 `RunStats` 计入统计，并由 `Session` 推 `history_appended`）-> 经 `r.emit` 发射 `model_request_ended(retryCount)` -> 锁外调用 `AfterModelRequest`；
  - 若 `BeforeModelRequest` 返回错误（`generic.internal_error`）或 `ModelRequestError`/`ModelRequestInterrupted` 写盘失败（以 `execution_storage_error` 为唯一主错经 `%w` 返回，原错误以 `%v` 附作诊断上下文写入 `praxis.log`，不污染 `errors.Is` 取消分支），因均为不可重试错误，`modelcall.Retry` 自动立即终止且绝不重试。
- **主/子同构纯单 Agent `Run` 与审批归属不变量**：
  - `Run` 持有本次执行绑定依赖与冻结快照（`ID`、`Session`、`Agent`、`Model`、`SystemPrompt`、`Tools *tools.ToolSet`、`Authorizer toolexecution.Authorizer`）、无锁实时运行态（`status atomic.Uint32` 表达 `executing|waiting`，`stats atomic.Pointer[core.RunStats]` 配合单调 `Span` 秒表）与生命周期控制（`ctx`/`cancel`/`done`）；
  - **审批完全归属主代理 `Run`**：仅主代理在构造 `Run` 时通过 `approval.Gate.ForRun(...)` 绑定 `*approval.RunGate` 作为 `Authorizer`，并注入绑定 `stage: "risk_review"` 的非流式 `CompleteReview`、`OnWaitingChanged` 与 `r.emit`；子代理 `Authorizer == nil`；`Loop` 仅透传 `toolexecution.Authorizer` 接口，零 `approval` 包依赖；
  - **`Run` 无互斥锁、无 `subagents` map、无 `userMessage` / `budget` / 输入 `offset` 字段**（初始消息为启动一次性入参，`userMessage` 仅在主代理装配 `approval.RunGate` 时按值透传）。
- **`SubagentGroup`（绑定当次主 Run 的子代理调度与汇报唯一所有者）**：
  - 仅归单次主 Run 所有，持局部 `mu` 管理：`closed bool`、`slots map[string]*subagentSlot`（活跃与已结束子代理）、`activeCount int`（严格 `<= 10`）、去重有序的 `reports` 队列与唤醒通道 `reportSignal`（无子代理指令队列）。
- **主子严格同生共死不变量**：
  - 任一子代理 `ctx` 由所属主 Run `ctx` 派生；主 Run 任何路径结算写入 `run_summary` 前必先调用 `SubagentGroup.CloseAndWait()`：置 `closed = true` 拒绝新派发 -> 锁外取消全部活跃子代理 -> 逐个 `<-slot.run.Done()` 等待彻底落盘结算；保证主 Run 进入任意终态时活跃子代理数恒为 0。

## 5. 关键流程与并发/异常边界

- **主/子同构 Run 执行与结算**：
  1. 启动 `Span` -> 触发 `Hooks.BeforeRun`（失败归类 `generic.internal_error`）-> 经 `r.emit` 发射 `run_started`；
  2. 通过 `Session.AppendHistory` 落盘本轮一次性初始输入消息（主代理 `user` 消息 / 子代理初始 `directive`；若为首次空日志由 `SessionLog` 自动先写 `HistoryHeader`），随后调用 `Session.ReadContextHistory(agent.ID)` 与 `context.Build(systemPrompt, history)` 构建初始 `ModelContext`；
  3. 构造 `LoopParams`（注入绑定好阶段的 `CompleteSummary`、`StreamIteration` 以及 `Tools`、`Authorizer`、`r.emit`）并委托同包 `Loop.Execute(ctx, modelCtx, params, r)` 驱动多轮 ReAct；全部运行期进度经 `r.emit` 统一收口，主代理审批等待经 `OnWaitingChanged` 切换 `Run.status`，每轮结束经 `LoopCallback.OnTurnEnded` 原子累加 `turnResult.Stats` 至 `Run.stats`（子代理同时记录最新非空 `AssistantMessage` 正文作终态汇报备选）；
  4. 退出循环进入 `settle`：主代理必先执行 `SubagentGroup.CloseAndWait()` 等全部子代理收尾 -> 子代理向组投递唯一一次 `final: true` 终态报告并减配额发 `subagent_released` -> 以独立短超时 `CommitTimeout` 调用 `Session.AppendHistoryAndSync` 写入 `run_summary{ run: RunStats, total: agent.Totals() + RunStats }` -> 成功调用 `agent.RecordSettlement` 并发射 `run_ended`；写盘失败则仍释放槽位并发射 `run_exited_uncommitted`（绝不伪造 `run_ended`）-> 触发 `Hooks.AfterRun`（错误仅记日志）-> `close(done)` 并释放主槽。
- **主子工具协作（`SubagentGroup` 实现 `tools.SubagentRuntime`）**：
  - `ListSubagents` 拷贝 `slots` 快照；`ListSubagentDefinitions` 从冻结配置过滤非 `primary` 定义；
  - `StartSubagent` 校验未关组、配额未满、目标定义合法且 `allowedTools` 严格属于主代理授权的只读免审批可委派子集 -> 预占配额、向 `Session.RegisterSubagent` 登记统一 `*session.Agent`、发 `subagent_started` 后启子 Run；
  - `WaitSubagents` 响应 `ctx`（30s 超时仅返回 `timed_out`，不取消子代理）与 `reportSignal`，返回去重后的阶段性与终态汇报；`ReportToMain` 将子代理阶段性进展推入 `reports` 并唤醒 `reportSignal`；`CancelSubagent` 仅取消目标子 Run。
- **并发与锁边界**：`slotsMu`、`SubagentGroup.mu` 只保护极短纯内存切换，严禁持锁调用模型、等待子报告/`Done` 或发射事件；固定锁序 `slotsMu -> SubagentGroup.mu`；`r.emit` 本身并发安全，支持只读并发工具段并发调用。
- **失败与取消边界**：`ctx` 取消归类 `interrupted`，故障归类 `failed` 并附稳定 `core.Failure`；回合中途中断必先投递 `turn_ended` 并回调 `LoopCallback.OnTurnEnded` 记账，再进入结算。

## 6. 代码落点

- 根路径：`backend/internal/core/run/`（下设独立子包 `approval/`、`toolexecution/`、`hook/`；具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`Coordinator` 彻底剥离会话开关与历史加载，只做纯运行期调度）**：零 SQLite 依赖，与 `internal/core/session` 清晰分工，避免上帝对象与双层透传。
- **取舍 2（极简业务 Callback + `Run` 绑定 `Emit` 统一收口，对外协议隔离落在宿主边界）**：仅在真正影响内核状态/控制流的节点设回调（`LoopCallback.OnTurnEnded`、`OnWaitingChanged`、`onDelta`），运行期进度直接经 `Run` 预绑定 `(SessionID, AgentID, RunID)` 的 `Emit` 统一发出，既避免为每个子包造重复的 Observer 转发层与双套事件结构体，又保证 `NewLoop`/`NewExecutor`/`NewGate` 构造期零全局 `Emitter`、且对外 JSON 投影严格隔离在 `sdk`/`wails` 边界。
- **取舍 3（单次模型尝试 Hook/事件/失败落盘收口为 `Run` 私有方法 + `modelcall.Retry` 函数组合）**：三类模型场景（`StreamIteration`、`CompleteSummary`、`CompleteReview`）共用同一份 `Run` 内部重试闭包，既保持 `modelcall` 零业务耦合，又免去多余的装饰器结构体与阶段字符串透传。
