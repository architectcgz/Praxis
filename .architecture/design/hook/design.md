---
id: design-hook
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-TOOL-01]
depends: [contract-error-protocol, design-core]
read_when: 为内核主操作前后扩展拦截、改写或只读观察逻辑，或修改 Hook 分发边界时读取。
---

# 内核扩展钩子（`hook`）设计

## 1. 职责与非职责

- **负责**：
  - 提供面向进程内主操作前后边界的统一扩展分发器 `Dispatcher`，使审计、指标统计、输入预处理、前置安全拦阻与后置联动与主流程解耦。
  - 在类型签名上严格隔离“受控改写”、“前置拦截”与“后置只读观察”三类权限。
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
| `BeforeUserInputHook` | `BeforeUserInput(ctx, UserInput) (string, error)` | 用户输入受控改写与拦截（`UserInput{ SessionID, Prompt }`，仅允许返回新 `prompt`，不可篡改 `SessionID`） |
| `BeforeRunHook` | `BeforeRun(ctx, RunStart) error` | Run 启动前置拦截（`RunStart{ SessionID, AgentID, RunID, Role, Model }`） |
| `AfterRunHook` | `AfterRun(ctx, RunResult) error` | Run 终态后置只读观察（`RunResult{ SessionID, AgentID, RunID, Outcome, FailureCode, Stats }`） |
| `BeforeModelRequestHook` | `BeforeModelRequest(ctx, ModelCall) error` | 单次模型请求前置拦截（`ModelCall{ SessionID, AgentID, RunID, TurnID, RequestID, Stage, RetryCount, Model }`） |
| `AfterModelRequestHook` | `AfterModelRequest(ctx, ModelCallResult) error` | 单次模型请求后置只读观察（`ModelCallResult{ ModelCall, StopReason, OutputBytes, Timing, Usage, Err }`） |
| `BeforeToolExecutionHook` | `BeforeToolExecution(ctx, ToolCall) error` | 单个工具执行前置拦截（`ToolCall{ SessionID, AgentID, RunID, TurnID, CallID, Name, Input }`） |
| `AfterToolExecutionHook` | `AfterToolExecution(ctx, ToolCallResult) error` | 单个工具执行后置只读观察（`ToolCallResult{ ToolCall, ErrorCode, Timing, Err }`） |
| `BeforeCompressionHook` | `BeforeCompression(ctx, Compression) error` | 上下文压缩前置拦截（`Compression{ SessionID, AgentID, RunID, RecordCount, EstimatedTokens }`） |
| `AfterCompressionHook` | `AfterCompression(ctx, CompressionResult) error` | 上下文压缩后置只读观察（`CompressionResult{ Compression, SummaryTokens, Changed, Err }`） |
| `Dispatcher` | `BeforeUserInput / BeforeRun / AfterRun / BeforeModelRequest / AfterModelRequest / BeforeToolExecution / AfterToolExecution / BeforeCompression / AfterCompression` | 按注册顺序分发上述 5 组对称切入点（`Before*` 遇错即停，`After*` 全部执行并 `errors.Join` 汇总） |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ModelChoice`、`Timing`、`Usage`、`RunStats`、`Error`）。
- 遵守的共享契约：`contract-error-protocol`。

## 4. 核心数据结构与状态不变量

- **值传递与白名单返回不变量**：所有入参均为只读值拷贝，禁止把共享可变切片或运行期主对象指针暴露给 Hook；仅 `BeforeUserInput` 允许通过返回值管道式改写 `Prompt`，其余 `Before*` 仅返回 `error` 决定放行或拦截。
- **改写后补检不变量**：`BeforeUserInput` 管道全部返回后，调用方必须对改写后的 `Prompt` 补做非空与有效 UTF-8 校验，再交由主流程落盘与执行。
- **安全顺序不变量**：`BeforeToolExecution` 不能绕过禁用工具校验或覆盖人工审批结果；`AfterToolExecution` 仅在真实回执提交后触发，严禁修改或重跑已执行工具。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - `BeforeUserInput`：按注册顺序串联管道 `nextPrompt, err := h.BeforeUserInput(ctx, current)`，任意一步报错即终止并丢弃中间值；
  - 其余 `Before*`：按注册顺序同步执行，首个返回非 nil 错误的处理器立即中止当前操作；
  - 全部 `After*`：按注册顺序同步执行全部已注册处理器，单处理器失败不阻断后续处理器，通过 `errors.Join` 汇总返回。
- **并发与锁边界**：`Dispatcher` 装配完成后内部切片不可变，无锁并发读；回调在业务锁外同步执行，注册处理器自身须支持多会话并发调用。
- **失败与取消策略**：
  - 所有 Hook 错误均包装为 `*hook.Error{ Point, Cause }`；
  - `BeforeUserInput`/`BeforeRun`/`BeforeModelRequest`/`BeforeCompression` 错误在调用边界归类为 `generic.internal_error`（不误报为用户参数错或 Provider 错，绝不触发 Provider 重试）；`BeforeToolExecution` 非取消错误在 `toolexecution` 边界仅阻断当前单个工具调用（记 `praxis.log` 并产出 `tool_execution_failed`，不影响同批其他工具）；
  - `After*` 汇总错误仅记录至 `praxis.log`，绝不改变已提交的业务事实或触发重试。

## 6. 代码落点

- 根路径：`backend/internal/core/run/hook/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（值传递 + 仅入口允许白名单值返回，禁传指针原地改）**：通过 Go 类型签名从源头杜绝 Hook 越权篡改 `SessionID`、共享历史切片或已批准的冻结工具参数，同时避免失败后的对象半污染；前提是 Hook 仅在请求/回合级触发，非高频微秒热路径。
- **取舍 2（仅依赖 `backend/core`，收拢为 5 组对称切入点）**：不再引入 `provider`/`tools`/`context` 内部类型，也不保留重复的 `OperationHook`/`Scope` 体系，避免循环依赖与接口碎片化；若未来确实需要为工具参数新增改写切入点，必须置于冻结参数与审批之前并沿用白名单值返回。
