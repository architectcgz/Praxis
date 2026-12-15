---
id: design-core
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-EXEC-02, REQ-MODEL-02, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-UI-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events]
read_when: 开发或修改跨层共享领域模型、历史条目内存结构、用量与耗时统计、业务事件或错误码原语时读取。
---

# 共享核心模型（`core`）设计

## 1. 职责与非职责

- **负责**：
  - 定义全系统（`internal/**`、`sdk`、`wails` 及未来 Flutter 桥接）共用的纯数据结构：项目、会话元数据、Agent 身份与定义、模型选择与用量、耗时快照、历史文件头与 5 类历史记录、内容块、业务事件载荷及稳定错误码。
  - 提供枚举合法性判别 `.Valid()`、协议推理续传状态自检 `ReasoningState.Validate()`、用量累加 `UsageTotals.Add(Usage)` 与结构化错误包装原语。
- **不负责**：
  - 不包含任何 ID 生成算法（UUIDv7、前缀规则归属 `internal/platform`）；全部资源与执行 ID 直接采用普通 `string`。
  - 不包含磁盘序列化编解码、SQL、网络 I/O、运行期锁或秒表计时器（通用 `Span` 秒表归属 `internal/platform`）。
  - 不依赖 `backend/internal/**`、`backend/sdk/` 或任何第三方库（仅依赖 Go 标准库）。

## 2. 对外接口

### 构造与装配依赖

纯值类型只依赖标准库，无装配期资源。公开值与运行实体分离，宿主不持有内部对象。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `core` | `EffectiveApprovalMode(global, session) ApprovalMode` | 计算有效审批模式 |
| `ProjectState` / `SessionState` / `ApprovalMode` / `MessageRole` / `ModelRequestStage` / `RunOutcome` / `ProviderProtocol` | `Valid() bool` | 判断共享枚举值是否属于受支持集合，供边界校验直接复用 |
| `ReasoningState` | `Validate() error` | 检查协议级推理续传状态的来源标识、受支持协议与限长合法 JSON 载荷 |
| `HistoryEntry` | `WithoutReasoningState() HistoryEntry` | 构造不含私有续传内容的展示值 |
| `UsageTotals` | `Add(value Usage)` | 仅累计已报告分项 |
| `AgentTotals` | `AddRun(stats RunStats)` | 累加单次结算 |
| `AgentTotals` | `AddModelUsage(requests uint64, usage UsageTotals)` | 累加独立模型请求（如空闲主动压缩）的请求次数与用量，`Runs`/`Turns`/`ToolCalls` 不变 |
| `ModelCatalog` | `Groups()` / `ListModels()` / `DefaultModel()` / `Get(choice ModelChoice)` | 值接收者只读查询冻结模型分组、选项、默认模型与配置；`Get` 未命中返回无参 `model.not_configured`（不回显未验证入参） |
| `Event` | `Kind() EventKind` | 从封闭载荷推导事件种类 |
| `core` | `CodeOf(err error) ErrorCode` | 匹配稳定业务码 |
| `core` | `ParamsOf(err error) map[string]any` | 取得受控参数 |

### 共享值结构

- **基础实体与配置模型**：
  - `Project`（项目 ID、名称、路径、启用或归档、创建与更新时间），`ProjectList` 分开返回正常项目页、可隔离异常条目和续页位置；`SessionList` 为会话元数据页。目录页由 `PageRequest` 指定 `limit` 与可选 `after`（上一页末项的时间与 ID），无后续页时不返回 `next`。
  - `Session`（`ID`, `ProjectID`, `Title`, `State`, `ApprovalMode *ApprovalMode`, `CreatedAt`, `UpdatedAt`）。元数据不表达是否打开。SDK 的 `ApprovalState` 是独立值快照（`SessionID`、`GlobalMode`、可空 `SessionMode`、`EffectiveMode`），不嵌入事件类型。
  - SDK 的公开提交结果 `SubmitResult` 只有 `RunID`；`OpenedSession` 包含元数据、首屏历史、主子代理摘要、审批快照与实时快照。内部执行请求和任务快照由运行模块持有，SDK 只投影公开值。
  - 提交中是任务阶段，不是 Agent 正式运行状态。`AgentState`（`idle|executing|waiting|interrupted|failed`）、`AgentRole`（`primary|subagent`）、`AgentDefinition`、`AgentDefinitions`（值语义不可变集合，提供 `Primary`/`Delegate`/`Get`/`Delegatable`/`DelegatableByID`）、`AgentSummary`（打开会话时的只读 Agent 摘要快照：`ID`、`Header`、`HasHistory`、`LastOutcome`、`Totals`）。
  - `ModelChoice`（`ProviderID`, `ModelID`, `ReasoningLevel`）、`ModelCatalog`（值语义不可变模型分组目录，全部只读查询方法使用值接收者）、`Usage`（4 个 `*int64` 指针分项）、`Timing`（`StartedAt`, `FinishedAt`, `DurationMS`, `FirstResponseMS`）。
- **历史模型（严格对齐 `contract-history-jsonl`）**：
  - `HistoryHeader`：历史文件第 1 行静态身份头（`Version`, `At`, `Role`, `Name`, `DefinitionID`, `ParentAgentID`），不混入历史分页列表。
  - `HistoryEntry`：单条带物理偏移的业务历史项（`Offset int64` 不落盘、`Kind HistoryKind`、`At time.Time` 及对应负载 `Message` / `Summary`（含可选 `RetainedOffsets []int64` 及仅空闲主动压缩携带的 `Compaction *CompactionStats`） / `ModelRequestError` / `ModelRequestInterrupted` / `RunSummary`）。
  - `HistoryPage`：反向分页读取 Agent 历史返回的只读页面切片（`Entries []HistoryEntry`、下一页物理游标 `NextCursor *int64` 与 `HasMore bool`）。
  - `ContentBlock`：`kind` 判别 5 类内容块（`text`、`thinking`、`reasoning_state`、`tool_call`、`tool_result`）。
  - `UsageTotals`、`RunStats`、`CompactionStats`、`AgentTotals`、`Failure`（`Code string` + 白名单 `Params map[string]any`）；`RunSummary` 仅携带单次执行统计 `Run RunStats`，空闲主动压缩落盘的独立 `Summary` 仅携带增量 `Compaction *CompactionStats`；`AgentTotals` 仅用于内存与对外快照/事件聚合，不落盘。
- **事件与错误原语**：
  - `Event` 使用 `EventSource` 和封闭的 `EventPayload`，始终包含 `ProjectID`、`SessionID`，按层级追加 Agent、Run、Turn 身份。`RunNotStarted` 与两个正式运行终态不同，见 `contract-events`。
  - `ErrorCode`、`Error`（承载 `Code string`、受控白名单 `Params map[string]any`、`Cause error`），支持 `errors.Is` / `errors.AsType`、`CodeOf(err)` 与 `ParamsOf(err)`；不携带自由文案 `PublicMessage`。

## 3. 依赖契约

- 消费的下层端口：无（仅 Go 标准库，处于整个依赖 DAG 最底端）。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`。

## 4. 核心数据结构与状态不变量

- **未知用量与零值分离**：`Usage` 的 4 个 token 分项均为 `*int64`（`nil` 表示上游未上报，`&0` 表示明确零值）；`UsageTotals.Add(u)` 仅在对应分项非 `nil` 时累加数值并递增对应 `*Reports` 计数，确保消费端可区分“从未上报”与“真实累计为 0”。
- **只读共享不变性**：`HistoryEntry` 一经 `storage` 写入并绑定物理 `Offset` 即视为不可变值；`context` 构建模型上下文时可直接共享只读指针，严禁原地修改已发布的 `ContentBlock` 或 `Timing` 指针。
- **单行结构与载荷对应**：`HistoryEntry.Kind` 必须与非空载荷指针严格一一对应（`message`/`summary`/`error`/`interrupted`/`run_summary` 五选一），`HistoryHeader` 仅用于 `offset == 0` 文件头。
- **错误脱敏边界**：对外与历史持久化错误统一仅暴露稳定 `Code` 与受控白名单 `Params`（与 `contract-history-jsonl` 的 `Failure` 同构），不构造或透传 `PublicMessage`；`Cause` 与 `Error()` 仅用于 `praxis.log` 内部诊断，前端与未来 Flutter 客户端按 `{ code, params? }` 本地化渲染提示文案。

## 5. 关键流程与并发/异常边界

- **正常流程**：`core` 仅包含值对象构造、枚举判别与纯计算（如 `UsageTotals.Add`、`AgentTotals.AddRun`、`AgentTotals.AddModelUsage`），无 I/O 与后台协程；持久化记录的完整 B3 校验由 `storage` 统一承担。
- **并发与锁边界**：所有发布后的结构体按不可变只读约定跨协程共享；无锁、无全局可变状态。
- **失败与取消策略**：`ModelCatalog.Get`、`ContentBlock.MarshalJSON` 与 `ReasoningState.Validate` 仅做纯值检查并返回带 `core.ErrorCode` 的结构化错误，不静默修补输入值。

## 6. 代码落点

- 根路径：`backend/core/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（共享值与字符串 ID）**：公开层只表达跨模块的数据和纯计算。运行实体、协调端口和资源所有权留在内部，宿主不依赖运行实现。
- **取舍 2（`HistoryHeader` 与 `HistoryEntry` 分离）**：文件头不进入 `HistoryEntry` 联合体，防止 `agent_meta` 意外混入历史分页列表、模型上下文或前端消息流。
- **取舍 3（历史条目只落单次增量，全历史累计 `AgentTotals` 纯内存聚合）**：`RunSummary` 只记录单次 `RunStats`，独立 `Summary` 只记录 `CompactionStats`，避免每行落盘重复前缀和与串账风险；冷开时由存储层按行前缀过滤并跨 Agent 并行累加出 `AgentTotals`。
