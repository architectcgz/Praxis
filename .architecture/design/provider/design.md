---
id: design-provider
layer: module
access: read-only
covers: [REQ-MODEL-02, REQ-EXEC-02]
depends: [contract-error-protocol, contract-events, contract-validation, design-core]
read_when: 开发或修改 OpenAI Chat / OpenAI Responses / Anthropic 三大协议编解码、非流式 Complete 与流式 Stream、代理 HTTP 客户端、SSE 流解析或上游错误脱敏时读取。
---

# 模型协议与路由（`provider`）设计

## 1. 职责与非职责

- **负责**：
  - 定义统一模型协议接口 `Provider` 与请求/响应原语，原生同时提供**单次非流式 JSON 请求（`Complete`）**与**单次流式 SSE 请求（`Stream`）**，屏蔽 OpenAI Chat Completions、OpenAI Responses 与 Anthropic Messages 三种协议的请求编码、推理状态续传、结构化输出及非流式/流式响应解码差异。
  - 在协议边界负责全部 B4 请求与响应校验（凭据存在性、协议枚举、请求编码、HTTP 2xx 与内容类型、非流式 JSON 体限长解码、SSE 帧大小与合法性、未声明工具却返回工具调用及响应块结构完整性）。
  - 提供无状态并发安全的协议路由器 `provider/router`、遵循全局代理策略且区分普通 HTTP 与流式读空闲超时的 `provider/httpclient`、以及有界缓冲/帧上限的 `provider/streaming`。
  - 提供跨协议 `tool_call` ID 确定性规范化与按真实协议编码口径的请求体积估算能力（供 `context` 预算检查复用）。
- **不负责**：
  - 不做失败重试与退避（归属 `internal/modelcall` 的重试包装器）；每次 `Complete` 与 `Stream` 严格只发一次上游 HTTP 请求。
  - 不做业务事件发射、Hook 拦截或历史落盘，也不读写配置文件（凭据只读接口与模型参数由上层注入）。
  - 不支持多模态输入、MCP 协议或上游服务端托管工具。

## 2. 对外接口

### 构造与装配依赖

- `router.New(credentials Credentials, client *httpclient.Client) *router.Router`
  - 注入依赖：`credentials`（只读凭据读取接口，按 `ProviderID` 取得 API Key）与 `client`（由 `httpclient.NewClient(proxy)` 构造的普通/流式代理 HTTP 客户端）；HTTP 超时、非流式 JSON 响应体上限（4 MiB）、上游错误体上限（16 KiB）与 SSE 流单帧上限（2 MiB）/事件通道缓冲（16）分别内聚为 `httpclient` 与 `streaming` 的包内常量。

### 方法清单

| 所属类型 / 包函数 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Provider`（接口） | `Complete(ctx context.Context, req Request) (Response, error)` | 发起单次非流式上游 HTTP JSON 请求（`stream: false`），校验 2xx 与 `application/json`，直接解码返回完整协议中立 `Response` |
| `Provider`（接口） | `Stream(ctx context.Context, req Request) (<-chan StreamEvent, error)` | 发起单次流式上游 HTTP/SSE 请求（`stream: true`），校验 2xx 与 `text/event-stream`，启单协程逐帧输出 7 种 `StreamEvent` |
| `router.Router` | 实现 `Provider` | 按 `req.Model.APIFormat` 路由至 OpenAI Chat / OpenAI Responses / Anthropic 协议实现，在请求边界注入 API Key |
| `provider` 包函数 | `ParseJSONObject` / `ValidateRequiredFields` / `DecodeObject` | 三大协议共享的外部 JSON 对象解析与必填非空字段校验原语 |
| `provider` 包函数 | `DecodeUsage` / `ValidateUsage` | 三大协议非流式与流式共享的可选用量字段容错解码与非负校验 |
| `provider` 包函数 | `ActiveTools(req Request) []tools.ToolDefinition` | 结合 `Tools`、`DeferredTools` 与 `LoadedTools` 计算本轮实际参与编码的工具目录 |
| `provider` 包函数 | `NormalizeToolCallIDs(...)` | 跨协议确定性规范化 `tool_call_id`，确保单轮内 `tool_call` 与 `tool_result` 严格配对 |
| `provider` 包函数 | `EstimateTokens(req Request) int` | 按目标协议真实编码口径估算请求输入 Token 体积，供 `context` 预算评估复用 |
| `httpclient` 包 | `NewClient(proxy)` / `DoJSON(req)` / `DecodeErrorResponse(resp) error` | 构造遵循代理策略的 HTTP 客户端（流式走带 1 分钟读空闲超时的流式传输层，非流式走普通请求并响应 `ctx` 超时与内置 4 MiB 响应体上限）及内置 16 KiB 限长脱敏错误解码 |
| `streaming` 包 | `Open` / `Start` / `SSEReader` | 校验 SSE 响应、有界缓冲流式解码与取消即时回收连接 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ModelConfig`、`HistoryEntry`、`ContentBlock`、`Usage`、`ReasoningState`、`Error`）、`backend/internal/tools`（仅工具定义元数据）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（第一层 `provider.StreamEvent`）、`contract-validation`（B4 外部模型 HTTP/SSE 响应边界校验）。

## 4. 核心数据结构与状态不变量

- **协议中立请求与非流式响应**：
  - `Request`：`PromptCacheKey`、`Model core.ModelConfig`、`SystemPrompt`、`Messages []core.HistoryEntry`、`Tools`、`DeferredTools`、`LoadedTools`、`OutputSchema *OutputSchema`（不含 API Key 凭据，不含 `SessionID`/`RunID`/`TurnID` 等业务运行标识；三大协议统一沿用配置边界已校验的 `Model.MaxOutputTokens`）。
  - `Response`（非流式 `Complete` 直接返回）：`Blocks []core.ContentBlock`、`Text string`、`ToolCalls []ToolCall`、`StopReason StopReason`、`Usage core.Usage`（零值表示未上报，与流式消费组装后的语义完全对齐）。
  - `StreamEvent`（流式 `Stream` 输出）：遵循 `contract-events` 第一层 7 种事件与 8 种统一 `StopReason`。
- **凭据隔离**：API Key 仅在 `router` 构造协议请求时注入 HTTP Authorization/Header，绝不放入 `Request`、日志、事件或历史记录；缺失所选 Provider 凭据时立即返回 `configuration.invalid`（`params: { providerId }`）。
- **编解码共享与思考/推理状态边界**：
  - 三套协议复用 `provider` 根包共享 JSON 对象解析/必填校验原语（`codec.go`）与可选用量容错解码/非负校验原语（`usage.go`），同时在非流式与流式路径间共享请求编码器（`encoder.go`），仅切换 `stream` 标志与流式专属字段（如 OpenAI Chat `stream_options.include_usage`）；
  - 三协议非流式与流式严格对齐 B4 完整性语义：仅含空拒答（`refusal == ""`）不视为拒答，最终无任何有效内容块（`len(blocks) == 0`）一律判定为协议契约违背；内层解码对协议违背统一返回原生 `error`，由各协议非流式 `Complete` 与流式 `streaming.Start` 单一出口统一包装为 `execution_contract_error`，仅上游业务错误直接返回 `ProviderError`；
  - OpenAI Responses 遇到 `failed` 终态时，在核验响应身份与终态一致后立即优先保留已合法解码的 `Usage` 并按上游错误码分类为 `ProviderError`（跳过失败快照的输出项完整性检查），非流式失败同样在返回值中保留已上报用量；
  - `thinking` 内容块仅作历史与前端展示，三大协议编码器一律跳过不回传模型；
  - `reasoning_state` 由协议解码器在 B4 解码边界一次绑定 `providerId + protocol + modelId`，仅在三者与当前目标模型完全一致时按原协议字段回传，不匹配则静默跳过。
- **跨协议工具 ID 兼容**：不同协议对 `tool_call_id` 字符集与长度有不同约束（如 Anthropic 与 OpenAI 差异），编码阶段通过确定性映射保持单轮内 `tool_call` 与 `tool_result` 的 `callId` 严格成对一致。
- **可重试性明确标注**：`httpclient` 与三协议解码器产出的错误显式区分可重试与不可重试：
  - **可重试**：网络/连接错误、意外 EOF、流空闲超时、HTTP `408` / `429` / `5xx` 及上游可重试业务错误码（如 `overloaded_error` / `rate_limit_error` / `server_error`）；
  - **不可重试**：HTTP `400` / `401` / `403` / `404` / `422`、不可重试上游业务错误码、缺凭据（`configuration.invalid`）、本地请求构造或响应体/SSE 契约违背（`execution_contract_error`）。

## 5. 关键流程与并发/异常边界

- **非流式流程（`Complete`）**：`router.Complete -> 取 API Key 并按 APIFormat 分派 -> 共享编码器构造 stream=false HTTP 请求 -> 普通 HTTP 往返校验 2xx 与 application/json -> 限长读取响应体并解码校验非空内容块 -> 单一出口将协议违背收口为 execution_contract_error、透传上游 ProviderError（Responses 失败终态保留合法用量）并返回协议中立 provider.Response`。
- **流式流程（`Stream`）**：`router.Stream -> 取 API Key 并按 APIFormat 分派 -> 共享编码器构造 stream=true HTTP 请求（含 PromptCacheKey / cache_control / OutputSchema） -> streaming.Open 校验 2xx 与 text/event-stream -> streaming.Start 启单协程解码 SSE 并输出 StreamEvent（Responses response.failed 优先输出合法用量并按上游错误码分类） -> 校验非空内容后发送 complete 并关闭通道`。
- **并发与锁边界**：`Router` 与 HTTP 客户端无请求态可变字段，可被多会话、多子代理并发复用；每次 `Complete` / `Stream` 独占独立响应体与解码状态。
- **失败与取消策略**：
  - 流式 `idleBody.Read` 每次等待超时后仅取消该次底层 HTTP 请求，HTTP/2 取消时补回 `parent.Err()` 避免误判；非流式请求受调用方 `ctx`（外层 `RequestTimeout`）直接控制，响应体超限时返回 `execution_contract_error`；
  - `streaming.Start` 通过 `context.AfterFunc` 在取消时立即关闭响应体；
  - `DecodeErrorResponse` 限长读取错误响应体仅存入内部 `Cause` 写 `praxis.log`，对外返回 `core.Error{ Code: "execution_provider_error", Params: { "httpStatus": statusCode }, Cause: ... }`，绝不将上游响应正文透传出边界；
  - 流式消费者提前中止须取消 `ctx` 并排空通道直至关闭，确保协程与连接及时回收。

## 6. 代码落点

- 根路径：`backend/internal/provider/`（含 `router/`、`httpclient/`、`streaming/`、`openai_chat/`、`openai_responses/`、`anthropic/`；具体文件清单统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（原生同时提供非流式 `Complete` 与流式 `Stream`）**：三套协议共享同一请求编码器，仅增加轻量的非流式完整 JSON 解码，即可让风险审核（`risk_review`）与摘要（`summary`）等非流式场景一次往返拿到完整结果，避免绕经 SSE 状态机拆帧再拼包；输出上限统一以配置边界已校验的 `Model.MaxOutputTokens` 为单一真相源，摘要与风险审核的输出篇幅通过提示词、Schema 与接收字节/容量上限收敛。
- **取舍 2（重试权归 `modelcall` 重试包装器、`provider` 仅标注可重试性）**：避免三套协议各自实现重复重试逻辑，同时由 `provider` 精准按 HTTP 状态码与故障来源标注是否可重试，杜绝盲目重试 401/400 等必败请求。
- **取舍 3（流式走读空闲超时、非流式走请求上下文超时）**：流式读空闲超时传输层只限制流式相邻字节间的空闲等待（默认 1 分钟），不误杀持续稳定输出长代码块的合法流；非流式与整次调用总超时统一由外层 `RequestTimeout` 兜底。
