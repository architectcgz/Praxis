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
  - 定义房间与渠道绑定模型（`RoomMeta`、`RoomBinding`、`RoomKind`、`ApprovalMode`、`RoomStatus`、`Schedule`）、人设定义（`AgentDefinition`、`AgentDefinitions` 含名称与别名匹配索引）、工具定义（`ToolDefinition`）、模型目录与能力标志（`ModelCatalog`、`ModelSpec`、`ModelCapabilities`、`Usage`、`Timings`）。
  - 定义遵循 `contract-history-jsonl` 的 `v:2` 轨迹记录结构体（`TranscriptRecord`、`ContentBlock`、`ReasoningState` 与 `OriginUser`/`OriginGroupObserve`/`OriginProactive`/`OriginJobSummary` 常量）、遵循 `contract-events` 的 6 变体 `StreamEvent`，以及遵循 `contract-error-protocol` 的 8 类 `AppError`。
- **不负责**：
  - 不包含网络请求、磁盘 I/O、数据库查询、并发调度、业务编排或外部边界校验逻辑。
  - 不依赖任何 `internal/**` 包或第三方库，不持有可变全局单例。

## 2. 对外接口

### 构造与装配依赖

- 纯值对象与辅助构造包，无全局状态与运行期依赖注入；按值或只读切片跨层共享。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `core` | `NewError(kind ErrorKind, userMessage string, cause error) *AppError` | 构造带安全用户文案与内部根因链的 8 类结构化错误 |
| `core` | `WrapError(kind ErrorKind, userMessage string, cause error) *AppError` | 包装已有错误并保留受控分类与脱敏用户文案 |
| `AppError` | `Error() string` / `Unwrap() error` / `Is(target error) bool` | 脱敏摘要输出与标准 Go 错误链解包 |
| `core` | `ErrorKindOf(err error) ErrorKind` | 提取最内层受控 `ErrorKind`，未知错误返回 `ErrExecution` |
| `core` | `UserMessageOf(err error) string` | 安全提取可面向聊天用户输出的提示文案，普通错误降级为通用安全文案 |
| `core` | `NewModelCatalog(providers, specs, defaultChoice) *ModelCatalog` | 构造不可变只读模型目录 |
| `ModelCatalog` | `Resolve(choice ModelChoice)` / `ResolveRef(ref, reasoningLevel)` / `Default()` / `List()` | 按坐标或字符串引用解析 `ModelSpec` 与能力标志，目录为空时不虚构默认值 |
| `core` | `NewAgentDefinitions(all []AgentDefinition) AgentDefinitions` | 构造只读人设集合并建立名称与别名索引（支持群聊按名/别名识别唤醒） |
| `AgentDefinitions` | `Primary()` / `Get(id)` / `MatchNameOrAlias(token)` / `All()` | 读取主 Agent（`primary`）及本地辅助人设（供 `ask_agent` 咨询） |
| `Usage` | `Add(other Usage) Usage` / `HasUsage() bool` | 合并用量统计，严格保留未知（`nil`）与已知零值（`&0`）语义区分 |
| `core` | `TextBlock` / `ThinkingBlock` / `ToolCallBlock` / `ToolResultBlock` | 构造规范的 `ContentBlock` 内容块 |

## 3. 依赖契约

- 消费的下层端口：仅 Go 标准库（`errors`、`fmt`、`strings`、`time`、`encoding/json`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`、`contract-history-jsonl`。

## 4. 核心数据结构与状态不变量

- **`RoomMeta`**：`{ ID, Alias, Kind, WorkDir, ApprovalMode, ActiveSegment, ActiveModel, CreatedAt, UpdatedAt }`。每个进程只承载本进程主 Agent（`primary`），房间元数据不维护多成员列表。
- **`RoomBinding`**：`{ ChannelType, ExternalChatID, RoomID, OwnerMemberID, BoundAt }`。每渠道至多绑定 1 个机器人，按 `(ChannelType, ExternalChatID)` 唯一映射至逻辑 `RoomID`。
- **消息来源常量（`transcript.go`）**：
  - `OriginUser = "user"`（触发运行的用户或同伴机器人输入）
  - `OriginGroupObserve = "group_observe"`（群聊未点名或超跳数消息的被动旁听记录，仅落盘不触发模型调用）
  - `OriginProactive = "proactive"`（主动关怀触发）
  - `OriginJobSummary = "job_summary"`（定时任务单行交接）
- **`ToolDefinition`**：`{ Name, Description, InputSchema json.RawMessage, ReadOnly bool }`，由 `toolcore`/`tools`/`mcp`/`skill` 构造并供 `provider` 直接编码发送，阻断 `provider -> tools` 耦合。
- **`ModelCapabilities`**：`{ MaxTokensField, PromptCache, StreamIncludeUsage, StrictSchema, ReasoningFormat, ThinkingMode, StructuredOutput }`，按协议预设合理默认值并允许按模型覆写。
- **`AgentDefinition`**：`{ ID, Name, Description, Aliases, Instructions, Model, ReasoningLevel, Tools, MCPServers, Skills }`，自 `agents/<id>/AGENT.md` 加载后冻结为不可变值。
- **`Usage`**：`{ Input *int64, Output *int64, CacheRead *int64, CacheWrite *int64, Reasoning *int64 }`，指针 `nil` 恒表示“未上报”，`&0` 恒表示“已知真实零值”。
- **`StreamEvent`**：仅允许 `contract-events` 定义的 6 种变体（`turn_started`/`text_delta`/`thinking_delta`/`tool_state`/`approval_required`/`run_finished`），每条携带 `RoomID`、`RunID`、`AgentID`，绝不承载 `ReasoningState` 或密钥。

## 5. 关键流程与并发/异常边界

- **正常流程**：配置层与存储层将不可信磁盘数据解析为 `core` 不可变值对象后跨层传递；引擎发射 `StreamEvent` 驱动守护与渠道层。
- **并发与锁边界**：所有数据结构在跨协程共享时保持不可变（或按值拷贝），零内部锁。
- **失败与取消边界**：`AppError` 为全仓错误唯一载体，支持标准 Go 错误链检查且默认隔离 `Cause` 防止误透传至聊天回复。

## 6. 代码落点

- 根路径：`backend/core/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（将 `ToolDefinition` 与 `ModelCapabilities` 收口到零依赖 `core`）**：避免 `provider` 为了编码工具定义而被迫导入 `tools` 进而间接拖拽 `memory`/`sqlite`，把整个后端依赖图压平为严格无环 DAG。
- **取舍 2（8 类 `AppError` 分离安全用户文案与内部根因链）**：面向聊天常驻形态，直接由后端生成安全 `UserMessage` + 8 类可编程 `ErrorKind`，在守住脱敏底线的同时保持错误定义极简稳定。
- **取舍 3（扁平指针 `Usage` 与显式 `OriginGroupObserve`）**：直接对应 `v:2` JSONL 结构，既区分未知用量与零值，又能离线清晰分辨群聊被动旁听消息与触发运行的输入。
