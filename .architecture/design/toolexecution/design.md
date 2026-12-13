---
id: design-toolexecution
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-TOOL-03]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-tools, design-approval, design-hook]
read_when: 开发或修改单轮工具批次的授权解析、两步参数准备、只读并发/写串行调度、Authorizer 接口、Hook 编排或进度事件投递时读取。
---

# 工具批执行与调度（`toolexecution`）设计

## 1. 职责与非职责

- **负责**：
  - 承接单轮模型产出的工具调用列表，按顺序完成“可用性与授权解析 -> B5 参数严格解码与冻结准备 -> 审批门控（仅主代理且工具需审批） -> 前置 Hook 拦截 -> 并发/串行执行 -> 超长输出截断转存 -> 后置 Hook 观察”的完整闭环。
  - 执行“不可用项即时回执、只读免审批项有界并发（受最大并发度上限约束）、写入或需审批项等待在途并行收尾后串行”的确定性调度策略，并按原始调用顺序归还整组执行结果。
  - 将工具层面的各类可恢复失败（未加载、被禁用、越权、参数非法、用户/风险拒绝、前置 Hook 拦截、执行报错、输出转存失败、超时、被中止）统一封装为符合 `contract-error-protocol` 的结构化 `core.Failure`，交由上层打包为单条 `role: tool` 历史消息原子落盘。
  - 在单个工具开始执行与产出回执时，经构造期注入的进程级 `Emitter` 配合单批 `BatchRequest.Source` 直接发射 `core.ToolStarted` 与 `core.ToolResult` 实时事件。
- **不负责**：
  - 不提供单工具独立停止接口（无 `StopCall`）；工具取消统一跟随所属 Run 的 `context.Context`。
  - 不持久化工具回执消息、不透传历史写入回调，也不直接推进模型循环（归属 `run`）。
  - 不实现具体业务工具逻辑、文件防逃逸算法、发现元工具可见性策略或审批挂起状态机（分别归属 `tools`、`platform/path` 与 `run/approval`）。

## 2. 对外接口

### 构造与装配依赖

- `NewExecutor(deps Dependencies) *Executor`
  - 注入依赖：`Emitter func(core.Event)`（跨会话共享的事件出口）、`Hooks *hook.Dispatcher`、`Spill tools.OutputSpill`、`InlineResultBytes int`、`MaxReadOnlyConcurrency int`（调用方按运行策略保证为正数）；运行期异常诊断直接经进程默认 `slog` 写入 `praxis.log`；构造完成后内部状态完全只读、无可变请求态，全进程并发安全复用。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Executor` | `ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error)` | 按“不可用项即时回执、只读免审批项有界并行、写或需审批项等待在途并行收尾再串行”执行单轮全部工具调用并按原序返回 `BatchResult`；`BatchRequest` 含 `Source core.EventSource`、`ProjectPath string`、`Calls []provider.ToolCall`、`ResolveTool func(name string) (tools.Tool, *tools.CallError)` 与可选 `Authorizer Authorizer`（主代理注入 `*approval.RunGate`，子代理为 `nil`）；`BatchResult` 含 1:1 对齐的 `Results []CallResult`（`CallID`/`ToolName`/`Result`/`Timing`）及汇聚后的 `ReviewUsage`/`ReviewAttempts` |
| `Authorizer`（入参接口） | `Authorize(ctx context.Context, req approval.Request) (approval.Result, error)` | 审批门控最小接口，由主代理的 `*approval.RunGate` 直接实现、子代理传 `nil`，使调用方 `Loop` 无需直接依赖 `approval` 包 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/tools`、`backend/internal/core/run/approval`、`backend/internal/core/run/hook`、`backend/internal/platform`、`backend/internal/provider`（仅 `ToolCall` 结构）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（构造 `core.Event{Source, Payload}` 并经 `Emitter` 投递 `core.ToolStarted` / `core.ToolResult`）、`contract-validation`（B5 模型参数严格解码 + 拒绝不可用工具）。

## 4. 核心数据结构与状态不变量

- **生命周期分层归属不变量**：
  - 应用级稳定依赖归属 `Executor`（构造期注入且只读）；
  - 批次级共享上下文归属私有值载体 `toolBatch`（持有 `*Executor`、`Source`、`ProjectPath`、`outputDir`、`Authorizer`），每批构造一次；
  - 单次调用仅传递本次独有的已解析非空 `tool` 与 `call`，解析失败在遍历入口即刻收口。
- **严格安全门控顺序不变量**：每个工具调用不可跳步地遵循以下顺序：
  1. **授权与加载可见性解析**：调用 `ResolveTool(name)`；返回 `*tools.CallError`（未注册、被禁用、越权或未加载延迟工具，含精准 `params.reason` 与提示文案）时直接产出 `CallResult` 并发射 `core.ToolResult`，绝不进入准备、审批或执行。
  2. **B5 严格参数解码与准备**：从 `tool.NewArguments()` 严格解码单个 JSON 对象（`DisallowUnknownFields`、拒绝尾随脏字节），交由 `tool.Prepare` 完成路径规范化、业务校验并产出冻结 `PreparedCall`；返回 `*tools.CallError` 时直接产出回执并发射 `core.ToolResult`。
  3. **审批门控（仅主代理且 `tools.RequiresApproval(tool)`）**：调用 `Authorizer.Authorize`；按 `approval.Outcome` 显式分支——`OutcomeApproved` 放行，`OutcomeRiskDenied` / `OutcomeApprovalDenied` 分别产出 `tool_risk_denied` / `tool_approval_denied` 回执并发射 `core.ToolResult`（子代理工具由上游 `ToolSet` 与系统工具注册保证全为免审批，不会进入本步）。
  4. **前置扩展钩子**：位于审批之后，调用 `Hooks.BeforeToolExecution(ctx, hook.ToolCall{ ... })`；首先核对外层 `ctx.Err()`，外层已取消时优先按 `tool_interrupted{reason:"canceled"}` 终止批；外层有效时的非取消错误仅阻断当前单个工具调用（记 `praxis.log`、产出 `tool_execution_failed` 并发射 `core.ToolResult`，不进入执行与后置钩子），不影响同批其他工具调用。
  5. **执行与输出截断**：发射 `core.ToolStarted` -> 执行 `PreparedCall.Execute(ctx) tools.ToolResult` -> 经 `Spill.BoundResult` 限制内联体积并转存超长正文 -> 若存在非取消诊断 `Cause` 仅按错误码记安全告警 -> 发射 `core.ToolResult`。
  6. **后置扩展钩子**：仅对实际进入执行路径的调用，在结果定型后同步触发 `Hooks.AfterToolExecution`（错误仅记 `praxis.log`，不影响已产出结果）。
- **并发与串行屏障不变量**：
  - 单层顺序遍历 `req.Calls`，以通道信号量（上限 `MaxReadOnlyConcurrency`）和 `sync.WaitGroup` 跟踪在途并行只读调用：不可用项当场回执；只读且免审批项直接有界并发执行；遇到非只读或需审批项时先 `wg.Wait()` 等待在途并行调用收尾，再按声明顺序独占串行执行；
  - 无论内部并发完成先后，最终 `BatchResult.Results` 严格保持与 `req.Calls` 一致的索引顺序，确保历史记录中 `tool_call` 与 `tool_result` 确定性对齐。
- **双类错误归属不变量**：
  - **工具级可恢复失败**（`tool_not_available`、`invalid_tool_call`、`tool_risk_denied`、`tool_approval_denied`、`tool_execution_failed`、`tool_output_save_failed`、`tool_timeout`、`tool_interrupted`）：统一编码进 `CallResult.Result` 正常返回，让模型在同一轮回执中看到准确原因并自主修正；
  - **批中止异常**（外部 `ctx` 取消、审批门控故障如风险审核落盘 `execution_storage_error`）：立即停止派发尚未启动的后续调用、补齐未启动槽位为 `tool_interrupted`（仅当 `abortErr` 匹配外层 `ctx.Err()` 时标 `canceled`，否则标 `interrupted`），并作为 `ExecuteBatch` 的 `error` 返回给 `run` 统一收敛。

## 5. 关键流程与并发/异常边界

- **正常流程**：`接收 BatchRequest -> 构造 toolBatch -> 单层遍历（不可用项即时回执；只读免审批有界并行；写或需审批项等在途并行收尾再串行；每项过安全门控 6 步并经 Emitter 实时投递进度） -> 汇总 Results 与 ReviewUsage -> 返回 BatchResult 交 run 原子写入单条 role:tool 消息`。
- **并发与锁边界**：`Executor` 与 `toolBatch` 均零可变共享状态、无内部锁；并行只读调用通过局部有界并发控制（通道信号量 + `sync.WaitGroup`）各自写入 `results[idx]` 独立槽位，无数据竞争；`ReviewUsage` 与 `ReviewAttempts` 仅在串行审批路径累加，无并发写冲突；工具执行错误完全由工具自身收口进 `ToolResult`，并发段无需共享致命错误归约状态。
- **失败与取消边界**：
  - 若 `ctx` 在某批中途被取消，在途工具直接随外层 `ctx` 中断，尚未启动的后续调用不再启动并补齐为 `tool_interrupted{reason:"canceled"}`；
  - 审批异常中存储故障优先于外层取消，确保 `abortErr` 与跳过槽位 `reason` 与 `run` 终态结算口径一致；
  - 工具回执内联体积受 `InlineResultBytes` 限制，超出部分由 `Spill.BoundResult` 完整落盘至当前会话私有临时目录并返回查阅路径；写入临时文件失败时产出 `tool_output_save_failed` 并记 `praxis.log`，不破坏主历史日志。

## 6. 代码落点

- 根路径：`backend/internal/core/run/toolexecution/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（只读免审批连续段并行、写或需审批工具严格串行）**：在保证多个只读工具并发低延迟的同时，确保连续写入、工具加载或人工审批按模型声明顺序确定性逐个处理，避免同时弹出多个互相干扰的审批弹窗与文件写竞争。
- **取舍 2（按生命周期隔离依赖：应用级 `Emitter` 构造注入、批次级 `Source` 值传递、单次调用只传 `tool`/`call`）**：稳定依赖一次注入且无可变状态，批次级载体 `toolBatch` 消除跨层参数搬运，同时入口解析收口使 `executeCall` 维持非空 `tool` 不变量。
- **取舍 3（工具失败全量收敛进 `ToolResult`，仅外层取消与审批系统故障中止批次）**：保持工具执行单通道返回契约，消除下游并发致命错归约与类型断言；同时保留未加载、禁用、越权与参数错的结构化回流，让模型在同一任务内自愈。
