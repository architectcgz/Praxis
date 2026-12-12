---
id: design-sdk
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-MODEL-01, REQ-MODEL-02, REQ-TOOL-01, REQ-TOOL-02, REQ-TOOL-03, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, NFR-02]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-platform, design-storage, design-config, design-bootstrap, design-session, design-run]
read_when: 开发或修改纯 Go SDK 公开应用门面、B1 外部入参校验、项目 CRUD 及项目下会话编排、只读模型目录或跨宿主事件订阅时读取。
---

# 纯 Go SDK 应用门面与外部校验边界（`sdk`）设计

## 1. 职责与非职责

- **负责**：
  - 作为业务核心对全部宿主（当前 `backend/wails` 桌面壳与未来 Flutter 移动端桥接）的**唯一公开 Go 应用入口**（满足 `NFR-02`），直接复用 `backend/core` 公开数据结构，不造空壳透传 DTO。
  - 承担 `contract-validation` 规定的 **B1 外部入参唯一校验边界**：对全部外部入参执行一次格式校验与文本规范化，进入内部包后按可信数据消费。
  - 直接承载外围**项目管理 CRUD**（串行注册判重、单项目损坏隔离列表、只允许改 `Name`/`State`、显式 `deleting` 状态与级联清理项目下全部会话）及**项目下会话管理入口**（校验归属后委托 `internal/core/session`），免去多余的 `service/` 中间层。
  - 提供会话搜索/打开/关闭/分页、任务提交与停运、主代理审批裁决、启动期只读模型目录查询、跨宿主事件订阅，以及全进程有序退出编排（含本次启动新建空会话清理）。
- **不负责**：
  - 严禁引入 Wails、桌面窗口对话框、文件资源管理器定位或 JSON 线缆传输壳（全部归属 `backend/wails/`）。
  - 不承担单会话 `opening/open/closing` 状态机、历史写入、ReAct 循环或主子并发调度（归属 `backend/internal/core/session` 与 `backend/internal/core/run`）。
  - 不提供界面配置编辑或运行期配置热重载（配置文件仅启动加载，修改后重启生效）；绝不向宿主暴露 API 密钥、`SystemPrompt`、`reasoning_state` 或内部可变 `Run`。

## 2. 对外接口

### 构造与装配依赖

- `Open(ctx context.Context, opts Options) (*App, error)`
  - 内部委托 `backend/internal/bootstrap` 完成固定 `.praxis/` 首启默认补齐、配置只读加载校验、存储打开、工具注册及 `internal/core/{session,run}` 装配，产出单应用根对象 `*App`（进程级无全局单例状态）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `App` | `Close(ctx) error` | 有序退出：关闭新提交准入 -> `Coordinator.Shutdown` 停完主/子 Run -> `session.Service.CloseAll` 刷盘关句柄 -> 清理本次启动新建且仍为空的会话 -> 关闭 SQLite 与事件分发器 |
| `App` | `CreateProject(ctx, req CreateProjectRequest) (core.Project, error)` | B1 校验名称与绝对目录路径（`EvalSymlinks` 并确认存在且为目录，失败返回 `project.invalid`）后持 `createMu` 经 `platform.PathKey` 扫描判重，生成 `projectID` 调 `storage/project.Save` 原子落盘 |
| `App` | `ListProjects(ctx, limit int) (core.ProjectList, error)` | B1 校验 `limit` 后扫描全部项目，返回按 `UpdatedAt` 倒序的 `Projects` 与单文件损坏清单 `Invalid`，单项目损坏不阻断正常项目 |
| `App` | `GetProject(ctx, projectID string) (core.Project, error)` | B1 校验 `projectID` 后读取单个项目元数据；缺失返回 `generic.not_found`，损坏透传 `storage.corrupted` |
| `App` | `UpdateProject(ctx, projectID string, req UpdateProjectRequest) (core.Project, error)` | B1 校验并确认未处于 `deleting` 态后，仅更新 `Name` 与/或 `State`（`active` \| `archived`）并刷新 `UpdatedAt` 原子落盘；**严禁修改 `Path`** |
| `App` | `DeleteProject(ctx, projectID string) error` | B1 校验并短锁登记 `deleting`（重复删返回 `request.conflict`）-> 先置 `archived` 阻断新建 -> 锁外分批委托 `session.Service.Delete` 停运并删除该项目下全部会话 -> 调用 `storage/project.Delete` 删元数据目录（绝不触碰用户本地代码目录） |
| `App` | `CreateSession(ctx, projectID, title string) (core.Session, error)` | B1 校验并确认项目非 `deleting` 且 `active`，委托 `session.Service.Create` 创建会话、刷新项目 `UpdatedAt`，并登记至本次启动新建会话集合供退出空会话清理 |
| `App` | `ListSessions(ctx, projectID string, limit int) ([]core.Session, error)` | B1 校验并确认项目存在，委托 `session.Service.ListByProject` 查询该项目下会话列表（仅查 SQLite） |
| `App` | `UpdateSession(ctx, projectID, sessionID string, req UpdateSessionRequest) (core.Session, error)` | B1 校验并核验会话归属 `projectID`；按需委托 `session.Service.Rename`（先改名防冲突 `request.conflict`）和/或 `session.Service.SetApprovalMode` |
| `App` | `DeleteSession(ctx, projectID, sessionID string) error` | B1 校验并核验会话归属 `projectID`，委托 `session.Service.Delete` 置 `closing`、停运活动主/子 Run 并彻底清理会话数据 |
| `App` | `SearchSessions(ctx, query string, limit int) ([]core.Session, error)` | B1 校验搜索词与 `limit`，委托 `session.Service.Search` 跨项目检索会话元数据（仅查 SQLite） |
| `App` | `OpenSession(ctx, sessionID string) (OpenedSession, error)` | B1 校验后委托 `session.Service.Open` 冷加载或复用 `open` 会话，返回首屏分页、主/子 Agent 摘要、有效审批模式与运行态快照 |
| `App` | `CloseSession(ctx, sessionID string) error` | B1 校验后委托 `session.Service.Close` 置 `closing`、停运活动任务并关闭句柄（保留历史） |
| `App` | `ReadHistoryPage(ctx, sessionID, agentID string, before *int64, limit int) (HistoryPage, error)` | B1 校验 ID、游标下界 `before >= 0` 与 `limit > 0`，委托 `session.Service.ReadHistoryPage` 按物理偏移倒序分页读取 |
| `App` | `MainLogPath(ctx, sessionID string) (string, error)` | B1 校验并确认会话存在，返回主日志本地绝对路径（供桌面壳定位文件） |
| `App` | `ResolveRevealPath(ctx, sessionID, rawPath string) (string, error)` | B1 校验并确认会话存在，按序对所属项目目录与当前会话私有输出转存目录调用 `platform.ResolveInRoot` 实检，映射为 `invalid_request` / `generic.not_found` 并返回安全绝对路径（供桌面壳在文件管理器中定位） |
| `App` | `SubmitUserInput(ctx, req SubmitUserInputRequest) (StartRunResult, error)` | B1 校验 `sessionID`、非空有效 UTF-8 文本与模型选择后，委托 `session.Service.SubmitUserInput` 异步启动主 Run 并立即返回 `{ RunID, StartedAt }` |
| `App` | `StopRun(ctx, sessionID, agentID, runID string) error` | B1 校验后委托 `run.Coordinator.StopRun` 按精确归属取消活动主 Run 或指定活跃子代理 |
| `App` | `ResolveApproval(ctx, decision ApprovalDecision) error` | B1 校验后委托 `run.Coordinator.ResolveApproval` 完成主代理单次人工审批裁决 |
| `App` | `ModelCatalog() core.ModelCatalog` | 无锁只读返回启动期加载的模型分组目录与全局默认模型（绝不含凭据） |
| `App` | `DefaultApprovalMode() core.ApprovalMode` | 无锁只读返回启动期加载的全局默认审批模式 |
| `App` | `Subscribe(handler func(core.Event)) (unsubscribe func())` | 注册宿主事件监听回调并直接投递不可变 `core.Event`；返回幂等退订函数 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/bootstrap`、`backend/internal/config`、`backend/internal/platform`（`id.go`、`path.go`）、`backend/internal/storage/project`、`backend/internal/core/session`、`backend/internal/core/run`。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`、`contract-validation`（B1 外部入参唯一校验实现）。

## 4. 核心数据结构与状态不变量

- **B1 一次校验与规范化不变量（`validate.go`）**：
  - 必填非空、长度上限与有效 UTF-8 校验，失败统一返回 `invalid_request` 或 `project.invalid`（仅携带白名单 `field`/`reason`，不回显原始非法输入）；
  - 项目名、会话标题与搜索词按规则一次 `TrimSpace` 规范化，用户输入正文校验非空且有效 UTF-8（保留用户内部换行与缩进）；
  - 资源 ID 统一经 `platform.ValidResourceID` 校验防路径穿越字符与保留名；分页校验 `limit > 0`（超上限自动钳位至配置最大值）与 `before >= 0`；审批模式严格限定 `ask`/`auto`/`bypass` 枚举（或 `nil` 表示继承全局）。
- **项目 `deleting` 与路径判重不变量**：
  - `createMu sync.Mutex` 仅串行化 `CreateProject` 的磁盘目录扫描判重与 `Save`，不阻塞读操作与会话执行；
  - `mu sync.Mutex` 仅保护极短纯内存 `deleting map[string]struct{}` 与本次启动新建会话表 `createdSessions map[string]struct{}`；`DeleteProject` 先登记 `deleting` 并原子落盘置为 `archived`，再锁外级联删会话，失败时可幂等重试。
- **跨宿主事件投递不变量**：`events.go` 维护只读切片拷贝或读写锁保护的订阅者表，投递 `core.Event` 时锁外按序调用，单个订阅者退订不影响其他订阅者；退出关闭后停止投递新事件。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 任意外部方法：`B1 入参校验与规范化 -> 动态前置状态检查（如非 closing/deleting、项目归属） -> 委托存储或 internal/core/{session,run} -> 直接返回 core 类型或 *core.Error`。
  - 有序退出（`App.Close`）：`标记 closed 拒绝新请求 -> Coordinator.Shutdown(ctx) -> session.Service.CloseAll(ctx) -> 遍历 createdSessions 对 IsEmptySession == true 的会话调 Delete 清理孤立空会话 -> 关闭 SQLite -> 清理订阅表`。
- **并发与锁边界**：`App.mu` 只保护极短纯内存映射，`createMu` 仅用于 `CreateProject` 短磁盘判重；严禁持锁调用 `session.Service`、`Coordinator`、事件回调或等待任务停运，跨层零嵌套锁。
- **失败与异常边界**：
  - B1 校验失败立即返回 `*core.Error`（`invalid_request` / `project.invalid`），不触发下层 I/O；
  - 项目更新/删除与会话归属不匹配分别返回 `request.conflict` / `generic.not_found`；
  - `App.Close` 阶段多步清理遇错时主错优先并通过 `errors.Join` 保留次错写 `praxis.log`，绝不跳过关闭 SQLite。

## 6. 代码落点

- 根路径：`backend/sdk/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（将项目 CRUD 与项目内会话编排直接收口在 `backend/sdk/`，取消中间 `service/` 层）**：没有任何 `internal/` 包依赖项目服务，将其与 B1 校验统一收口在 `sdk` 既消除空壳转发层，又使 `internal/core/` 严格只聚焦 `session` 与 `run` 两大核心运行域。
- **取舍 2（SDK 直接复用 `backend/core` 公开类型与 `*core.Error`）**：Wails 与未来 Flutter 桥接共享同一份零拷贝类型与校验边界，不在 `sdk` 内复制平行 DTO。
- **取舍 3（由 `App` 追踪本次启动新建空会话并在 `Close` 末尾统一清理）**：仅清理当前进程生命周期内新建且未写入任何内容的空会话，避免误删用户历史数据，也避免 `core/session` 承担进程退出编排职责。
