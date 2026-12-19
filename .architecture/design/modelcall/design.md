---
id: design-modelcall
layer: module
access: read-only
covers: [REQ-MODEL-02, REQ-EXEC-02, REQ-HIST-03]
depends: [contract-error-protocol, contract-events, design-core, design-platform, design-provider]
read_when: 修改纯净模型调用接口 Complete/Stream、非侵入计时装饰器 WithTiming 或带抖动/Retry-After/防重复流式重试的 Retry 时读取。
---

# 纯净模型调用与重试（`modelcall`）设计

## 1. 职责与非职责

- **负责**：
  - 定义纯净抽象接口 `Client`（非流式 `Complete` 与流式 `Stream`），将底层 `provider.Provider` 封装为保序组装的统一 `Response`（出错时仍完整保留已接收的 `Partial` 内容块与已上报 `Usage`）。
  - 提供非侵入式计时装饰器 `WithTiming(base Client) Client`，复用 `platform.Span` 测量总耗时 `LatencyMs` 与首字响应耗时 `TTFTMs`（在首个有效正文/思考增量回调触发）。
  - 提供通用重试执行器 `Retry`，支持阶梯退避 + `+/-20%` 随机抖动、尊重上游 `Retry-After` 响应头（封顶 `60s`）、总请求超时与跨尝试累计 `TotalUsage`，并**严格禁止在已向用户发射可见文本增量后的流中途静默重试**（避免聊天气泡出现重复拼接文字）。
- **不负责**：
  - 零业务参数校验（不校验模型配置、上下文预算或工具授权）。
  - 不直接写 JSONL 轨迹，也不直接发射 `core.StreamEvent`（上层 `engine` 在 `attempt` 闭包内记录 `trace(event="retry")` 与流回调）。

## 2. 对外接口

### 构造与装配依赖

- `NewClient(p provider.Provider) Client`：零可变状态，全进程并发复用。
- `WithTiming(base Client) Client`：在装配期包裹 `Client` 自动采集 `LatencyMs` 与 `TTFTMs`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Client`（接口） | `Complete(ctx context.Context, req provider.Request) (Response, error)` | 非流式单次请求，适用于上下文摘要、风险审核与群聊轻量路由 |
| `Client`（接口） | `Stream(ctx context.Context, req provider.Request, onDelta func(Delta)) (Response, error)` | 流式单次请求，经 `onDelta` 回调实时增量并按 `OutputIndex` 保序组装完整块 |
| `modelcall` | `WithTiming(base Client) Client` | 非侵入计时装饰器，填充 `Response.LatencyMs` 与 `Response.TTFTMs` |
| `modelcall` | `Retry(ctx context.Context, policy RetryPolicy, attempt func(ctx context.Context, attemptIndex int) (Response, bool, error)) (Response, error)` | 通用退避重试执行器；闭包返回 `emittedUserDelta bool`，一旦已发射用户可见增量则立即禁止静默重试 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`backend/internal/provider`。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（仅消费第一层 `provider.ProviderEvent`）、`contract-validation`（内部可信零校验区）。

## 4. 核心数据结构与状态不变量

- **`Delta`**：`{ Kind, Text, ToolCall }`，绝不包含 `ReasoningState`。
- **`Response`**：`{ Blocks []core.ContentBlock, Text string, ToolCalls []provider.ToolCall, StopReason provider.StopReason, LatencyMs int64, TTFTMs int64, Usage core.TokenUsage, Attempts int, TotalUsage core.TokenUsage }`。
- **已发射不可重放不变量**：若某次流式尝试已经向用户侧推送了至少一段 `text_delta`，即使后半段发生网络抖动也绝不静默重试，防止流式气泡出现“重头再说一遍”的错乱输出，而是直接返回错误交上层明确提示。
- **跨尝试不漏账不变量**：无论 `Retry` 最终成功、超时还是中止，均将全部已执行尝试的 `Usage` 累加进 `Response.TotalUsage` 并记录真实 `Attempts`。

## 5. 关键流程与并发/异常边界

- **正常与重试流程**：
  1. 若 `policy.TotalTimeout > 0` 则派生带超时子上下文；
  2. 执行 `attempt(attemptCtx, i)` 并累计 `Attempts` 与 `TotalUsage`；
  3. 成功即返回；失败时按优先级检查：存储主错（`ErrStorage`）立即透传 -> 外层取消/超时收敛为 `ErrExecution(canceled | timeout)` -> 若 `emittedUserDelta == true` 或 `!provider.IsRetryable(err)` 或已达 `MaxAttempts` 则直接返回原 `*core.AppError`；
  4. 计算等待时间：优先取上游 `Retry-After`（封顶 `60s`），否则取阶梯退避基数叠加 `+/-20%` 抖动，等待期间持续监听 `ctx.Done()`。
- **并发与锁边界**：无任何共享可变状态，零内部锁。
- **失败与取消边界**：调用方取消 `ctx` 时 `Stream` 必须排空底层 `ProviderEvent` 通道直至关闭，防止连接与 goroutine 泄漏；所有返回错误均保持规范 `*core.AppError`。

## 6. 代码落点

- 根路径：`backend/internal/modelcall/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（流式尝试显式上报 `emittedUserDelta` 阻断中途静默重试）**：首字到达前的 429/连接重置安全重试对用户无感知；首字输出后的断流若静默重试会造成流式聊天体验错乱，显式区分两类时机最为干净。
- **取舍 2（退避叠加随机抖动并尊重封顶 `Retry-After`）**：避免多房间或定时任务同时遇上游限流时发生惊群同步重试，同时防止异常大的 `Retry-After` 让用户无限干等。
