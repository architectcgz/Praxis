---
id: design-modelcall
layer: module
access: read-only
covers: [REQ-MODEL-02, REQ-EXEC-02]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-platform, design-provider]
read_when: 开发或修改纯净模型请求接口 Client（非流式 Complete / 流式 Stream）、流式保序组装、非侵入计时装饰器 WithTiming 或通用重试函数 Retry 时读取。
---

# 纯净模型请求与重试封装（`modelcall`）设计

## 1. 职责与非职责

- **负责**：
  - 定义纯净的抽象模型请求接口 `Client`，明确区分**非流式请求（`Complete`）**与**流式请求（`Stream`）**两类语义，直接消费协议中立 `provider.Request`，供对话迭代、上下文摘要与风险审核等任意场景按需选用。
  - 提供零重试、无状态、零计时耦合的**纯净单次模型请求器 `NewClient`**，封装 `provider.Provider` 调用、流式实时增量回调（`onDelta`）以及按 `OutputIndex` 保序组装完整响应块（出错时保留已收到的 `Partial` 块与已上报 `Usage`）。
  - 提供同接口**非侵入计时装饰器 `WithTiming(base Client) Client`**，复用 `platform.Span` 从外侧测量 `Complete` 与 `Stream`（包裹 `onDelta` 首次回调记录 `FirstResponseMS`）的单调耗时并填充 `Response.Timing`，不侵入核心请求实现。
  - 提供纯净的**通用重试函数 `Retry`**，统一为任意单次模型尝试闭包提供可选总超时（`RequestTimeout`）、最大尝试次数（`MaxAttempts`）、可重试故障阶梯退避收敛以及跨尝试全量计费聚合（`Attempts` 与 `TotalUsage`），并将当前 `retryCount` 直接传入尝试闭包供上层记录进度或落盘。
- **不负责**：
  - **不发射任何业务推送事件**（零 `Emitter` 依赖，不依赖 `contract-events` 第二层业务事件，不感知 `SessionID` / `AgentID` / `RunID` / `TurnID` / `Stage`）。
  - **不落盘任何历史记录**（不持有存储或历史写入回调，不构造或写入 `core.ModelRequestError`、`core.ModelRequestInterrupted`、`message` 或 `summary`，不依赖 `contract-history-jsonl`）。
  - **不驱动业务扩展 Hook**（零 `hook.Dispatcher` 依赖；`BeforeModelRequest` / `AfterModelRequest`、尝试级事件发射与失败/中止尝试落盘 `ModelRequestError` / `ModelRequestInterrupted` 统一归属上层 `Run` 的模型调用闭包）。
  - **不做任何业务内容或结构化响应校验**（无 `Validate` 回调；协议与格式校验归属 `provider`，风险审核 JSON 与 `StopReason` 业务校验归属 `approval/review`，上下文容量评估归属 `context`/`run`）。

## 2. 对外接口

### 构造与装配依赖

- `NewClient(p provider.Provider) Client`
  - 仅注入底层协议抽象 `p provider.Provider`（通常为 `*router.Router`）；构造零可变状态、零重试、零计时的纯净单次模型请求器，全进程并发复用。
- `WithTiming(base Client) Client`
  - 非侵入接口装饰器：包装任意 `Client`，在装配期叠加基于 `platform.Span` 的首次响应与总耗时统计。

### 方法清单

| 所属类型 / 包函数 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Client`（抽象接口） | `Complete(ctx context.Context, req provider.Request) (Response, error)` | 非流式模型请求入口：直接委派 `provider.Complete` 一次 HTTP JSON 往返并记录 `Timing`，返回完整 `Response`（适用于 `risk_review`、`summary` 等无需流式展示的场景） |
| `Client`（抽象接口） | `Stream(ctx context.Context, req provider.Request, onDelta func(Delta)) (Response, error)` | 流式模型请求入口：委派 `provider.Stream` 消费 SSE 事件流，按需通过 `onDelta` 回调实时增量并按 `OutputIndex` 组装有序块，返回完整 `Response`（适用于 `iteration` 等实时流式场景） |
| `modelcall` 包函数 | `WithTiming(base Client) Client` | 非侵入计时装饰器：包裹任意 `Client`，复用 `platform.Span` 测量 `Complete` 与 `Stream` 首次增量和总耗时并回填 `Response.Timing` |
| `modelcall` 包函数 | `Retry(ctx context.Context, policy RetryPolicy, attempt func(ctx context.Context, retryCount int) (Response, error)) (Response, error)` | 通用重试执行器：按调用方传入的 `RetryPolicy`（`run` 侧默认 `MaxAttempts=8`、`RequestTimeout=10m`、`Backoffs=[1s, 3s, 5s, 10s, 30s]`，超出阶梯沿用 `30s`；`RequestTimeout <= 0` 时沿用调用方 `ctx`）驱动单次尝试闭包，按尝试序号传入 `retryCount`，仅对可重试瞬态故障按阶梯退避重试，并跨全部尝试累加 `Attempts` 与 `TotalUsage` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ContentBlock`、`Usage`、`UsageTotals`、`Timing`、`Error`）、`backend/internal/platform`（`Span` 单调秒表，仅由 `WithTiming` 消费）、`backend/internal/provider`（`Provider`、`Request`、`Response`、`StreamEvent`、`ToolCall`、`StopReason`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（仅消费第一层 `provider.StreamEvent`，不发射第二层业务事件）、`contract-validation`（零业务校验边界）。

## 4. 核心数据结构与状态不变量

- **`Delta`（流式实时回调载荷）**：
  - `Kind`（`text_delta` | `thinking_delta` | `tool_call`）、`Text string`、`ToolCall provider.ToolCall`；绝不包含 `reasoning_state`，从源头防止协议续传密文外泄至展示层。
- **`Response`（统一模型响应）**：
  - `Blocks []core.ContentBlock`、`Text string`、`ToolCalls []provider.ToolCall`、`StopReason provider.StopReason`、`Timing *core.Timing`、`Usage core.Usage`（单次尝试或末次尝试用量，零值表示未上报）、`Attempts int`（累计尝试次数）、`TotalUsage core.UsageTotals`（本调用全部尝试含失败重试的合计用量）。
  - **失败返回值保真不变量**：即便 `Complete`、`Stream` 或 `Retry` 返回 `err != nil`，返回值 `Response` 仍完整携带已收集的 `Blocks`（流中途失败/中止的 `Partial` 内容块）、`Timing`、`Usage`、`Attempts` 与 `TotalUsage`，供上层按失败/中止分别落盘 `ModelRequestError` / `ModelRequestInterrupted` 及准确汇总统计。
- **非侵入计时装饰器（`WithTiming`）**：复现同一 `Client` 接口并复用 `platform.Span`，在 `Complete` 返回与 `Stream` 首个有效 `onDelta` 回调处记录 `FirstResponseMS`，结束时以只读副本填充 `Response.Timing`；核心 `NewClient` 保持零 `time` 与计时耦合。
- **内容块保序组装不变量（`Stream`）**：流消费期收集 `text_delta`、`thinking_delta`、`reasoning_state` 与 `tool_call`，合并相邻同索引文本/思考块并按 `OutputIndex` 稳定排序生成 `Response.Blocks`，保证流式组装结果与协议原始输出顺序一致；`Complete` 直接透传协议层已解码的有序块，不经流式通道绕行。

## 5. 关键流程与并发/异常边界

- **纯净单次请求流程（`NewClient` + `WithTiming`）**：
  - **`Complete(ctx, req)`**：调用 `provider.Complete(ctx, req)` -> 返回单次 `Response{ ..., Usage, Attempts: 1, TotalUsage }`（失败时仍保留 `Attempts: 1` 与可能已上报的 `Usage` 并原样返回 `core.Error`）；外层 `WithTiming` 负责起停 `platform.Span` 填充 `Timing`。
  - **`Stream(ctx, req, onDelta)`**：调用 `provider.Stream(ctx, req)` -> 消费 `<-chan provider.StreamEvent`：收到 `text_delta`/`thinking_delta`/`tool_call` 且 `onDelta != nil` 时同步回调，收到 `reasoning_state` 直接入块但不回调（来源身份已由 `provider` 解码边界绑定），收到 `usage` 归并用量，收到 `complete` 闭合流，收到 `error` 或 `ctx` 取消时排空通道并保留已收 `Partial` 块与已上报 `Usage` -> 返回单次 `Response` 与错误；外层 `WithTiming` 通过包裹 `onDelta` 在首次有效增量记录 `FirstResponseMS` 并在退出时填充 `Timing`。
- **通用重试流程（`Retry`）**：
  - 当 `RequestTimeout > 0` 时派生总超时 `timeoutCtx`（否则直接沿用调用方 `ctx`），循环 `retryCount = 0 .. MaxAttempts-1`：调用 `attempt(timeoutCtx, retryCount)` -> 无论成败均将本次 `attemptResp.TotalUsage` 并入 `totalUsage` 并按实际发起次数累加 `totalAttempts`；
  - 成功时回填 `Attempts` 与 `TotalUsage` 立即返回；
  - 失败时严格按优先级决策：
    1. **持久化主错优先**：错误码为 `execution_storage_error` 时优先于取消与总超时，立即终止并原样返回；
    2. **外层取消与总超时优先**：检查外层 `ctx.Err()`（取消原样返回 `context.Canceled`，截止超时归 `execution_timeout`）及 `RequestTimeout` 总超时（归 `execution_timeout`，以 `%v` 附末次错误供诊断而不污染错误链），优先于普通重试；
    3. **重试判定与非重试错透传**：仅当 `provider.IsRetryable(err)` 为真（网络连接/断流、意外 EOF、流空闲超时、HTTP 408/429/5xx）且未达 `MaxAttempts` 时按配置的退避阶梯等待重试（默认 `1s -> 3s -> 5s -> 10s -> 30s -> 30s -> 30s`，退避等待期间继续响应外层取消与总超时）；不可重试错误或重试耗尽时，已编码业务错误（`core.CodeOf(err) != ""`）原样透传，未编码的 `context.Canceled` / `context.DeadlineExceeded` 分别透传或归 `execution_timeout`，其余未编码错误归 `execution_provider_error`；
  - 任意退出路径均保真回填累计的 `Attempts` 与 `TotalUsage`，绝不漏账。
- **并发与锁边界**：纯净单次请求器与 `Retry` 函数均零可变请求态、无内部锁，可跨会话、跨子代理并发复用；单次调用内各次重试严格串行。

## 6. 代码落点

- 根路径：`backend/internal/modelcall/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（纯净请求器 `Client` + 高阶重试函数 `Retry`，零多余包装壳）**：`Client` 直接接收 `provider.Request`，`Retry` 直接通过闭包参数交付 `retryCount`，使上层 `Run` 只需普通私有方法即可组合 Hook、尝试事件与失败落盘，彻底避免额外请求包装结构体与装饰器样板类型。
- **取舍 2（非流式 `Complete` 与流式 `Stream` 分离）**：风险审核与摘要直接调用 `Complete` 走非流式 HTTP JSON 往返，对话轮次调用 `Stream` 走 SSE 流式实时增量；两类路径共享同一 `Retry` 函数与上层记账逻辑，既不强迫非流式场景经过 SSE 拆帧再组装，也不重复实现重试。
- **取舍 3（失败返回仍保真携带 `Partial`、`Timing` 与累计 `TotalUsage`）**：通过返回值本身传递单次部分产出与跨重试累计用量，让上层按失败/中止分别落盘 `ModelRequestError` / `ModelRequestInterrupted` 并由 `Retry` 精确汇总计费，不引入额外副作用通道。
