---
id: design-provider
layer: module
access: read-only
covers: [REQ-MODEL-02, REQ-EXEC-02]
depends: [contract-error-protocol, contract-events, contract-validation, design-core]
read_when: 修改官方与第三方中转/国产大模型协议适配、ModelCapabilities 能力开关、NormalizeBaseURL、CJK Token 估算或共享代理传输时读取。
---

# 多协议模型适配层（`provider`）设计

## 1. 职责与非职责

- **负责**：
  - 统一抽象与路由三大模型协议（`openai_chat`、`openai_responses`、`anthropic`），支持官方 API、自定义路径前缀的第三方聚合中转站及国产思考模型（DeepSeek-R1、Qwen3、GLM、Kimi 等）。
  - 折叠路由、有界事件流通道、路径感知 `NormalizeBaseURL`、跨协议工具 ID 归一化、中英文准确 Token 估算及共享代理 `http.Transport` 构造至根包 `provider`，下设 3 个干净协议子包（总计 4 个包）。
  - 依据 `core.ModelCapabilities` 精细开关各协议特性（令牌上限字段、Prompt Cache、流式用量、严格 Schema、`reasoning_content` 解码与同回合续传、Anthropic thinking 与结构化输出），并在解码层对常见第三方中转偏差做宽容归一。
  - 在 B4 边界强制响应体上限（8 MiB）、空内容块契约拦截、使用 `strings.Builder` 线性拼接流式工具参数，以及区分瞬态可重试与确定性不可重试错误（如 Bad URL / TLS `x509`）。
- **不负责**：
  - **严禁依赖 `tools`、`toolcore`、`memory`、`storage` 或 `config`**（只消费 `core.ToolDefinition`、`core.ModelCapabilities` 与请求级凭据）。
  - 不执行自动重试或业务事件发射（归属 `design-modelcall` 与 `design-engine`）；不实现任何厂商专有工具延迟发现协议。

## 2. 对外接口

### 构造与装配依赖

- `NewRouter(transport *http.Transport) *Router`：构造跨协议路由器，共享连接池与代理配置，凭据随单次 `Request` 注入（支持 `/reload` 无缝生效新密钥与新模型）。
- `NewHTTPTransport(cfg ProxyConfig) (*http.Transport, error)`：导出统一代理传输供 `provider`、`tools/web` 与 `mcp` 复用。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Provider`（接口） | `Complete(ctx context.Context, req Request) (Response, error)` | 发起单次非流式 HTTP 请求并返回有序内容块与用量 |
| `Provider`（接口） | `Stream(ctx context.Context, req Request) (<-chan ProviderEvent, error)` | 发起单次流式 SSE 请求，返回有界通道（缓冲 16），结束必关闭 |
| `provider` | `NewHTTPTransport(cfg ProxyConfig) (*http.Transport, error)` | 按 `environment`/`direct`/`explicit` 构造共享 HTTP 传输（含合理连接与 TLS 超时） |
| `provider` | `NormalizeBaseURL(raw string, defaultSuffix string) (string, error)` | 路径感知 URL 规范化：去除尾 `/`，仅当路径为空或 `/` 时追加 `/v1/`，原样保留 `/v4`、`/api/paas/v4`、`/compatible-mode/v1` 等中转路径 |
| `provider` | `EstimateTextTokens(text string) int` | 中英文均衡 Token 估算（CJK 字符按 `(nonASCII*6+4)/5` 约 1.2 tokens/字，ASCII 按约 0.25 tokens/字节） |
| `provider` | `IsRetryable(err error) bool` | 判断错误是否为瞬态可重试上游错误（读 `AppError.Retryable`，明确排除确定性 `*url.Error` 与 TLS `x509`） |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、官方 OpenAI / Anthropic Go SDK、Go 标准库。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（第一层 `ProviderEvent`）、`contract-validation`（B4 外部模型响应边界）。

## 4. 核心数据结构与状态不变量

- **`Request`（平面协议中立请求）**：`{ Provider, Protocol, BaseURL, APIKey, Model, Capabilities core.ModelCapabilities, SystemPrompt, Messages, Tools []core.ToolDefinition, PromptCacheKey, ReasoningLevel, MaxOutputTokens, JSONSchema }`。
  - **前缀缓存隔离不变量**：`PromptCacheKey` 由上层按 `(roomID, agentID)` 构造，确保同一群聊房间内不同人设的缓存互不污染。
- **三大协议能力开关与中转容错规则**：
  - **`openai_chat`**：支持 `max_completion_tokens` vs `max_tokens` 切换、`sendPromptCacheKey`、`sendStreamIncludeUsage`、`strictJSONSchema` 与 `reasoningFormat`（`effort` | `reasoning_content` 解码至 `thinking_delta` 并支持同回合工具调用续传 | `none`）；宽容解码将带 `tool_calls` 却返回 `finish_reason == "stop"` 的响应归一为 `StopToolCalls`，并容忍非连续工具 delta 索引。
  - **`anthropic`**：支持 `promptCache`（顶层 `cache_control` 开关）、`thinkingMode`（`adaptive` | `enabled` | `disabled` | `omit`）、`structuredOutput`（`output_config` | `prompt_json`）；`SystemPrompt` 为空时省略 `system` 字段。
  - **`openai_responses`**：干净的原生 Responses 编解码与同源 `reasoningState` 续传，零厂商工具搜索 hack。
- **空块与体积保护不变量**：响应与单帧读取严格受限于 8 MiB；模型返回成功状态码但解码得到 0 个有效内容块时一律返回 `ErrUpstream(contract_violation)`，不把静默空回复当作正常完成。

## 5. 关键流程与并发/异常边界

- **正常流程**：`Router` 按 `req.Protocol` 派发至对应子包 -> 按 `Capabilities` 编码 -> 发起 HTTP/SSE 请求 -> 解码为 `Response` 或 `<-chan ProviderEvent`（流式工具参数通过 `strings.Builder` 线性拼接）。
- **并发与锁边界**：`Router` 与三协议适配器无可变请求态，完全并发安全；客户端连接池由共享 `*http.Transport` 统一复用。
- **失败与取消边界**：HTTP 408/429/5xx、意外 EOF、连接重置与流读空闲超时归 `ErrUpstream(..., retryable=true)` 并提取 `Retry-After`；400/401/403、确定性 `*url.Error`（非法地址、TLS `x509` 校验失败）与契约违背归 `retryable=false`；所有原始响应体绝不暴露到 `UserMessage`。

## 6. 代码落点

- 根路径：`backend/internal/provider/`（含 `anthropic/`、`openai_chat/`、`openai_responses/`，具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（4 包精简结构聚合公共路由与流驱动）**：将路由、有界流驱动与通用 HTTP/URL 辅助直接收口进根包 `provider`，三大协议各自独占子包，减少碎片化跳转且对外仅暴露极简接口。
- **取舍 2（能力标志 `ModelCapabilities` 驱动协议编码）**：国内外中转站与模型迭代极快，通过按协议预设 + `config.yaml` 单模型覆写即可灵活适配新模型，无需按厂商名硬编码分支或重编译代码。
- **取舍 3（将中文估算权重调整为 ~1.2 tokens/字）**：真实主流分词器下中文接近 1.0-1.3 tokens/字，修正过高估算避免中文长对话过早无谓压缩。
