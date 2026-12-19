---
id: design-core
layer: module
access: read-only
covers: [REQ-EXEC-02, REQ-MODEL-02, REQ-HIST-01, REQ-HIST-03]
depends: [contract-error-protocol, contract-events, contract-history-jsonl]
read_when: 修改跨层零依赖共享模型、工具定义、模型能力标志、轨迹记录、6 变体 StreamEvent 或 8 类 AppError 时读取。
---

# 公开共享领域模型（`core`）设计

## 1. 职责与非职责

- **负责**：
  - 提供全后端单向依赖、零外部包耦合（仅依赖 Go 标准库，`FanOut = 0`）的共享领域值对象与协议模型。
  - 定义 `RoomMeta`、`AgentSpec`（含 `AgentBinding` 工具/MCP/技能绑定声明）、`ToolDefinition`（自工具层上收，彻底解耦 `provider` 与 `tools`）、`ModelCatalog`、`ModelProfile` 与 `ModelCapabilities`（官方/中转/国产兼容标志）。
  - 定义遵循 `contract-history-jsonl` 的 `v:2` 轨迹记录结构体（`TranscriptRecord`、`ContentBlock`、`TokenUsage`、`ReasoningState`，并为未来 QQ 多模态 `image`/`audio` 预留 `ContentBlock` 槽位）、遵循 `contract-events` 的 6 变体 `StreamEvent`，以及遵循 `contract-error-protocol` 的 8 类 `AppError`。
- **不负责**：
  - 不包含网络请求、磁盘 I/O、数据库查询、并发调度、业务编排或外部边界校验逻辑。
  - 不依赖任何 `internal/**` 包或第三方库，不持有可变全局单例。

## 2. 对外接口

### 构造与装配依赖

- 纯值对象与辅助构造包，无全局状态与运行期依赖注入；按值或只读切片跨层共享。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `core` | `NewAppError(kind ErrorKind, reason, userMsg string, cause error) *AppError` | 构造带安全用户文案与内部根因链的 8 类结构化错误 |
| `core` | `NewUpstreamError(reason, userMsg string, httpStatus int, retryable bool, cause error) *AppError` | 构造带状态码与可重试标记的外部上游错误 |
| `AppError` | `Error() string` | 仅返回脱敏摘要（`kind`、`reason` 与 `UserMessage`），绝不泄露内部 `Cause` |
| `AppError` | `Unwrap() error` | 暴露内部 `Cause` 供 `errors.Is`/`errors.As` 与日志消费边界排查 |
| `AppError` | `Summary() ErrorSummary` | 投影为可安全写入 `v:2` JSONL 的脱敏错误摘要 |
| `core` | `KindOf(err error) ErrorKind` | 通过 `errors.As` 提取最内层受控 `ErrorKind`，未知错误返回 `ErrExecution` |
| `core` | `UserMessageOf(err error) string` | 安全提取可面向聊天用户输出的提示文案，普通错误降级为通用安全文案 |
| `ModelCatalog` | `Find(providerID, modelID string) (ModelProfile, bool)` | 在只读模型目录中按坐标查找模型配置与能力标志 |
| `ModelCatalog` | `Default() (ModelProfile, bool)` | 返回目录配置的全局默认模型，目录为空时不虚构默认值 |
| `TokenUsage` | `Add(other TokenUsage) TokenUsage` | 合并两条用量统计，严格保留未知（`nil`）与已知零值（`&0`）语义区分 |
| `ContentBlock` | `TextOnly() string` | 提取消息块中的纯文本展示正文（忽略 `thinking` 与 `reasoningState`） |

## 3. 依赖契约

- 消费的下层端口：仅 Go 标准库（`errors`、`fmt`、`strings`、`time`、`encoding/json`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`、`contract-history-jsonl`。

## 4. 核心数据结构与状态不变量

- **`ToolDefinition`**：`{ Name, Description, InputSchema json.RawMessage, Source string }`，由 `toolcore`/`tools`/`mcp`/`skill` 构造并供 `provider` 直接编码发送，阻断 `provider -> tools` 耦合。
- **`ModelCapabilities`**：`{ MaxTokensField, SendPromptCacheKey, SendStreamIncludeUsage, StrictJSONSchema, ReasoningFormat, PromptCache, ThinkingMode, StructuredOutput }`，按协议预设合理默认值并允许按模型覆写。
- **`AgentSpec`**：`{ ID, Name, Aliases, DefaultModel, ReasoningLevel, SystemPrompt, ToolsBinding, MCPServers, SkillBinding }`，自 `AGENT.md` 加载后冻结为不可变值。
- **`TokenUsage`**：`{ In *int64, Out *int64, CacheRead *int64, CacheWrite *int64 }`，指针 `nil` 恒表示“未上报”，`&0` 恒表示“已知真实零值”，不使用位压缩或报告计数编码。
- **`StreamEvent`**：仅允许 `contract-events` 定义的 6 种变体，每条携带 `RoomID`、`RunID`、`AgentID`、`Turn`，绝不承载 `ReasoningState` 或密钥。

## 5. 关键流程与并发/异常边界

- **正常流程**：配置层与存储层将不可信磁盘数据解析为 `core` 不可变值对象后跨层传递；引擎发射 `StreamEvent` 驱动渠道层。
- **并发与锁边界**：所有数据结构在跨协程共享时保持不可变（或按值拷贝），零内部锁。
- **失败与取消边界**：`AppError` 为全仓错误唯一载体，支持标准 Go 错误链检查且默认隔离 `Cause` 防止误透传至聊天回复。

## 6. 代码落点

- 根路径：`backend/core/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（将 `ToolDefinition` 与 `ModelCapabilities` 收口到零依赖 `core`）**：避免 `provider` 为了编码工具定义而被迫导入 `tools` 进而间接拖拽 `memory`/`sqlite`，把整个后端依赖图压平为严格无环 DAG。
- **取舍 2（8 类 `AppError` 分离安全用户文案与内部根因链）**：面向聊天常驻形态，直接由后端生成安全 `UserMessage` + 8 类可编程 `ErrorKind`，在守住脱敏底线的同时保持错误定义极简稳定。
- **取舍 3（扁平指针 `TokenUsage` 直观表达用量与未知态）**：直接对应 `v:2` JSONL 的 `{"in":..,"out":..,"cacheRead":..,"cacheWrite":..}`，让 `jq` 与人工排障一目了然且不丢失未知/零值区分。
