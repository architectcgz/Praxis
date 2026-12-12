---
id: design-hook
layer: module
access: read-only
covers: [REQ-WS-02, REQ-EXEC-01, REQ-EXEC-02, REQ-TOOL-01]
depends: [contract-error-protocol, design-core]
read_when: 只读输入检查、拒绝与取消分类、主消息提交后观察、Run 结果或模型与工具扩展点时读取。
---

# 内核扩展钩子（`hook`）设计

## 1. 职责与非职责

- **负责**：
  - 提供五组前置检查与后置观察，供受信任的进程内扩展和内置命名组件使用。
  - Hook 入参只读，不能替换输入或篡改业务身份。
- **不负责**：
  - 不暴露面向终端用户的外部动态脚本插件或配置文件式 Hook 管理。
  - 不承载审批裁决、重试控制或事务提交，不在持有业务锁期间执行回调。
  - 不依赖 `provider`、`tools`、`context` 或 `storage`（仅依赖 `backend/core`，避免成为循环依赖枢纽）。

## 2. 对外接口

### 构造与装配依赖

- `NewDispatcher(hooks ...any) (*Dispatcher, error)`
  - 装配期冻结注册顺序，要求每个注册项非 nil 且至少实现下列 1 个业务切入点接口；`Dispatcher == nil` 时所有分发方法为空操作，主流程零额外开销。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `BeforeUserInputHook` | `BeforeUserInput(ctx, input UserInput) error` | 主任务占槽后按序检查同一份正文，首错停止 |
| `AfterUserInputHook` | `AfterUserInput(ctx, input UserInput) error` | 仅主用户消息刷盘并发出启动事件后同步观察；不处理子代理指令 |
| `InputRejection` | `Error() string` | 仅输出安全码；用户提示来自专用 Message 字段 |
| `BeforeRunHook` | `BeforeRun(ctx, RunStart) error` | 正式运行后的执行检查；主输入已持久化，失败走结算 |
| `AfterRunHook` | `AfterRun(ctx, RunResult) error` | 正式 Run 终态观察，包含是否确认结算及只读结果 |
| `BeforeModelRequestHook` | `BeforeModelRequest(ctx, ModelCall) error` | 单次模型请求前置拦截（`ModelCall{ SessionID, AgentID, RunID, TurnID, RequestID, Stage, RetryCount, Model }`） |
| `AfterModelRequestHook` | `AfterModelRequest(ctx, ModelCallResult) error` | 单次模型请求后置只读观察（`ModelCallResult{ ModelCall, StopReason, OutputBytes, Timing, Usage, Err }`） |
| `BeforeToolExecutionHook` | `BeforeToolExecution(ctx, ToolCall) error` | 单个工具执行前置拦截（`ToolCall{ SessionID, AgentID, RunID, TurnID, CallID, Name, Input }`） |
| `AfterToolExecutionHook` | `AfterToolExecution(ctx, ToolCallResult) error` | 单个工具执行后置只读观察（`ToolCallResult{ ToolCall, ErrorCode, Timing, Err }`） |
| `BeforeCompressionHook` | `BeforeCompression(ctx, Compression) error` | 上下文压缩前置拦截（`Compression{ SessionID, AgentID, RunID, RecordCount, EstimatedTokens }`） |
| `AfterCompressionHook` | `AfterCompression(ctx, CompressionResult) error` | 上下文压缩后置只读观察（`CompressionResult{ Compression, SummaryTokens, Changed, Err }`） |
| `hook` | `NewDispatcher(hooks ...any) (*Dispatcher, error)` | 按注册顺序构造分发器；各切入点分发方法与上列对应接口同签名 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ModelChoice`、`Timing`、`Usage`、`RunStats`、`Error`）。
- 遵守的共享契约：`contract-error-protocol`。

## 4. 核心数据结构与状态不变量

- `UserInput` 含 ProjectID、SessionID、AgentID、RunID、Prompt 及是否为首条用户输入的事实（以本次追加前的主历史为准）。前后使用同一份只读原文，不能把回调结果用作正文。
- `RunStart` 含两级坐标、AgentID、RunID、Role、Model。`RunResult` 含两级坐标、AgentID、RunID、Role、Outcome、FailureCode、Stats、Totals、UserInput、FinalOutput 及结算确认信息。未确认时不得虚增累计；只给最终答复正文，不泄露思考、系统指令或工具过程。
- 普通观察者也能读取这些正文；仅允许可信注册者，不默认写日志。禁止传递内部可变指针或可变切片。
- **安全顺序不变量**：`BeforeToolExecution` 不能绕过禁用工具校验或覆盖人工审批结果；`AfterToolExecution` 仅在真实回执提交后触发，严禁修改或重跑已执行工具。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - `BeforeUserInput` 只在持有主槽后调用。不同处理器之间观察任务取消；耗时回调必须传递 ctx 或主动检查，取消不能强杀任意函数。输入被拒或写入失败时不调用 `AfterUserInput` 或 `AfterRun`。
  - 其余 `Before*`：按注册顺序同步执行，首个返回非 nil 错误的处理器立即中止当前操作；
  - 全部 `After*`：按注册顺序同步执行全部已注册处理器，单处理器失败不阻断后续处理器，通过 `errors.Join` 汇总返回。
- **并发与锁边界**：`Dispatcher` 装配完成后内部切片不可变，无锁并发读；回调在业务锁外同步执行，注册处理器自身须支持多会话并发调用。
- **失败与取消策略**：
  - 所有 Hook 错误均包装为 `*hook.Error{ Point, Cause }`；
  - 首先核对外层任务 Context。外层已取消或超时按 `request_canceled` 或 `request_timeout`；外层有效时，仅 `BeforeUserInput` 返回的专用 `InputRejection` 映射为 `input.rejected`，`params.message` 按 `contract-error-protocol` 限制。普通错误（含内部局部超时）为 `generic.internal_error`。
  - `BeforeRun`、`BeforeModelRequest`、`BeforeCompression` 故障归 `generic.internal_error`，不进入 Provider 重试。`BeforeToolExecution` 非取消失败只阻断当前工具并生成 `tool_execution_failed`。
  - `After*` 汇总错误仅记录至 `praxis.log`，绝不改变已提交的业务事实或触发重试。

## 6. 代码落点

- 根路径：`backend/internal/core/run/hook/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（输入不可变）**：校验和执行均以同一正文为准，前置检查只能拒绝，不能向历史注入指令。
- **取舍 2（同步观察）**：通用 Hook 只依赖公开值。耗时的标题模型调用由 Naming 单独登记和回收，不能阻塞执行槽。
