---
id: design-toolexecution
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-TOOL-03]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-tools, design-approval, design-hook]
read_when: 开发或修改单轮工具批次的授权校验、两步参数准备、只读并发/写串行调度、Authorizer 接口、Hook 编排或进度载荷投递时读取。
---

# 工具批执行与调度（`toolexecution`）设计

## 1. 职责与非职责

- **负责**：
  - 承接单轮模型产出的工具调用列表，按顺序完成“可用性与授权检查 -> B5 参数严格解码与冻结准备 -> 审批门控（仅主代理且工具需审批） -> 前置 Hook 拦截 -> 并发/串行执行 -> 超长输出截断转存 -> 后置 Hook 观察”的完整闭环。
  - 严格执行“只读工具并发（受最大并发度上限约束）、写入/有副作用工具串行”的确定性调度策略，并按原始调用顺序归还整组执行结果。
  - 将工具层面的各类可恢复失败（未加载、被禁用、越权、参数非法、用户/风险拒绝、执行报错、被中止）统一封装为符合 `contract-error-protocol` 的结构化 `core.Failure`，交由上层打包为单条 `role: tool` 历史消息原子落盘。
  - 在单个工具开始执行与产出回执时，通过调用方注入的已绑定身份函数 `BatchRequest.Emit` 直接产出 `core.ToolStarted` 与 `core.ToolResult` 进度载荷。
- **不负责**：
  - **构造期零全局 `Emitter` 依赖**：不持有全局事件总线，不构造 `core.EventSource`（事件信封归属 `Run` 统一绑定）。
  - 不提供单工具独立停止接口（无 `StopCall`）；工具取消统一跟随所属 Run 的 `context.Context`。
  - 不持久化工具回执消息、不透传历史写入回调，也不直接推进模型循环（归属 `run`）。
  - 不实现具体业务工具逻辑、文件防逃逸算法或审批挂起状态机（分别归属 `tools`、`platform/path` 与 `run/approval`）。

## 2. 对外接口

### 构造与装配依赖

- `NewExecutor(deps Dependencies) *Executor`
  - 注入依赖：`Hooks *hook.Dispatcher`、`Spill tools.OutputSpill`、`InlineResultBytes int`、`MaxReadOnlyConcurrency int`（默认 8）；运行期异常诊断直接经进程默认 `slog` 写入 `praxis.log`；构造期零 `Emitter` 依赖、无可变请求态，全进程并发安全复用。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Executor` | `ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error)` | 按“只读免审批项有界并发、遇到写/需审批/不可用项先等在途并行收尾再串行”执行单轮全部工具调用并按原序返回 `BatchResult`；`BatchRequest` 含 `SessionID`、`AgentID`、`RunID`、`TurnID`、`ProjectPath`、`Calls []provider.ToolCall`、`ResolveTool func(name string) tools.Tool`、`Authorizer Authorizer`（主代理注入 `*approval.RunGate`，子代理为 `nil`）与可选 `Emit func(core.EventPayload)`（由 `Run`/`Loop` 预绑定 `(ProjectID, SessionID, AgentID, RunID, TurnID)`，支持只读并发调用）；`BatchResult` 含 1:1 对齐的 `Results []CallResult`（`CallID`/`ToolName`/`Result`/`Timing`/`Executed`）及汇聚后的 `ReviewUsage`/`ReviewAttempts` |
| `Authorizer`（入参接口） | `Authorize(ctx context.Context, req approval.Request) (approval.Result, error)` | 审批门控最小接口，由主代理的 `*approval.RunGate` 直接实现、子代理传 `nil`，使调用方 `Loop` 无需直接依赖 `approval` 包 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/tools`、`backend/internal/core/run/approval`、`backend/internal/core/run/hook`、`backend/internal/platform/timing.go`、`backend/internal/provider`（仅 `ToolCall` 结构）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（仅构造 `core.ToolStarted` / `core.ToolResult` 载荷值并交由 `BatchRequest.Emit` 投递）、`contract-validation`（B5 模型参数严格解码 + 拒绝被禁用/未加载工具）。

## 4. 核心数据结构与状态不变量

- **严格安全门控顺序不变量**：每个工具调用不可跳步地遵循以下顺序：
  1. **授权与加载可见性检查**：通过 `ResolveTool(name)` 查找；未注册、被 `tools.json` 禁用、超出当前 Agent 权限或尚未通过 `load_tools` 加载的延迟工具，一律直接产出 `tool_not_available`（绝不绕过禁用开关进入审批或执行，即便会话处于 `bypass` 模式），并经 `req.Emit` 发送 `core.ToolResult`。
  2. **B5 严格参数解码与准备**：从 `tool.NewArguments()` 严格解码 JSON（`DisallowUnknownFields`、拒绝尾随脏字节），直接交由 `tool.Prepare` 完成路径规范化、业务校验并产出冻结的 `PreparedCall`；失败产出 `invalid_tool_call` 并经 `req.Emit` 发送 `core.ToolResult`。
  3. **审批门控（仅主代理且 `tools.RequiresApproval(tool)`）**：调用 `Authorizer.Authorize`；拒绝时原样透传 `approval.Result.Denial`（`tool_risk_denied` 或 `tool_approval_denied`）并经 `req.Emit` 发送 `core.ToolResult`（子代理工具由上游 `ToolSet` 与系统工具注册保证全为免审批，不会进入本步）。
  4. **前置扩展钩子**：位于审批之后，调用 `Hooks.BeforeToolExecution(ctx, hook.ToolCall{ ... })`；返回非取消错误仅阻断当前单个工具调用（记 `praxis.log`、产出 `tool_execution_failed` 并经 `req.Emit` 发送 `core.ToolResult`，不进入执行与后置钩子），绝不影响同批其他工具调用，也不覆盖拒绝结果或绕过审批；若因外层 `ctx` 取消返回则按取消终止批。
  5. **执行与输出截断**：经 `req.Emit` 发送 `core.ToolStarted` -> 执行 `PreparedCall.Execute(ctx)` -> 经 `Spill.BoundResult` 限制内联体积并转存超长正文 -> 经 `req.Emit` 发送 `core.ToolResult`。
  6. **后置扩展钩子**：仅对实际进入执行路径的调用，在结果定型后同步触发 `Hooks.AfterToolExecution`（错误仅记 `praxis.log`，不影响已产出结果）。
- **读写并发计数与串行屏障不变量**：
  - 单层顺序遍历 `req.Calls`，以通道信号量（上限 `MaxReadOnlyConcurrency`）和 `sync.WaitGroup` 跟踪在途并行调用数：只读且免审批项直接有界并发执行；遇到非只读、需审批或不可用项时先等待当前在途并行调用全部收尾，再按声明顺序独占串行执行；
  - 无论内部并发完成先后，最终 `BatchResult.Results` 严格保持与 `req.Calls` 一致的索引顺序，确保历史记录中 `tool_call` 与 `tool_result` 确定性对齐。
- **双类错误分流不变量**：
  - **工具可恢复失败**（`tool_not_available`、`invalid_tool_call`、`tool_risk_denied`、`tool_approval_denied`、`tool_execution_failed`（含前置 Hook 单工具拦截）、`tool_output_save_failed`、`tool_timeout`、`tool_interrupted`）：编码进对应 `CallResult.Result` 正常返回，让模型在同一轮回执中看到准确原因并自主修正；
  - **系统级致命错误**（外部 `ctx` 取消、风险审核或工具落盘 `execution_storage_error`）：立即停止派发尚未启动的后续调用、补齐未启动槽位为 `tool_interrupted`，并作为 `ExecuteBatch` 的 `error` 返回给 `run` 统一收敛。

## 5. 关键流程与并发/异常边界

- **正常流程**：`接收 BatchRequest -> 单层遍历（只读免审批有界并行，写/审批/不可用先等在途并行收尾再串行；每项过安全门控 6 步并经 req.Emit 实时投递进度） -> 汇总 Results 与 ReviewUsage -> 返回 BatchResult 交 run 原子写入单条 role:tool 消息`。
- **并发与锁边界**：`Executor` 本身零可变共享状态、无内部锁；并行只读调用通过局部有界并发控制（通道信号量 + `sync.WaitGroup`）各自写入 `results[idx]` 独立槽位，无数据竞争；`ReviewUsage` 仅在串行审批路径累加，无并发写冲突。
- **失败与取消边界**：
  - 若 `ctx` 在某批中途被用户停止 Run 取消，在途工具直接随外层 `ctx` 立即中断，尚未启动的后续调用不再启动并补齐为 `tool_interrupted{reason:"canceled"}`；
  - 工具回执内联体积受 `InlineResultBytes` 限制，超出部分由 `Spill.BoundResult` 完整落盘至当前会话私有临时目录并返回查阅路径，避免大输出撑爆上下文；
  - 若 `Spill` 临时文件写入失败，返回 `tool_output_save_failed` 并记 `praxis.log`，不破坏主历史日志。

## 6. 代码落点

- 根路径：`backend/internal/core/run/toolexecution/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（只读免审批连续段并行、写或需审批工具严格串行）**：在保证多个 `read_file`/`list_subagents` 并发低延迟的同时，确保连续 `apply_patch`、`bash`、`load_tools` 或人工审批按模型声明顺序确定性逐个处理，避免同时弹出多个互相干扰的审批弹窗与文件写竞争。
- **取舍 2（构造期零全局 `Emitter`，通过 `BatchRequest.Emit` 直连 `Run` 唯一事件出口）**：既不构造多余的专用 Observer 转发层，又确保全部工具进度仍经 `Run` 统一补齐信封并汇流输出。
- **取舍 3（将未加载、禁用、越权与参数错统一回流为结构化工具错误）**：让模型在同一任务内获知明确失败原因（如先调 `load_tools` 或修正参数）以自愈，而不直接把整次主 Run 判死；系统级存储故障与取消仍严格中断上抛。
