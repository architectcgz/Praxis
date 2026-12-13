---
id: design-sdk
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-MODEL-01, REQ-MODEL-02, REQ-TOOL-01, REQ-TOOL-02, REQ-TOOL-03, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, NFR-02]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-platform, design-storage, design-config, design-bootstrap, design-project, design-session, design-run, design-naming]
read_when: 开发或修改纯 Go SDK 公开应用门面、B1 外部入参校验、项目 CRUD 及项目下会话编排、只读模型目录或跨宿主事件订阅时读取。
---

# 纯 Go SDK 应用门面（`sdk`）设计

## 1. 职责与非职责

- 所有宿主唯一业务入口。负责 B1 校验、应用级准入与排空、Project 注册表、元数据操作、项目与会话删除、直接协调 Session 与 Coordinator、退出清理及事件订阅。
- 不暴露 `internal` 类型、句柄或具体运行实体。不实现会话状态机、Hook 分发、SQL、JSONL 解码或 Wails 适配。

## 2. 对外接口

### 构造与装配依赖

- `sdk.Open` 调用 bootstrap 装配运行依赖。每个 App 独立持有 Runtime、项目注册表、本次启动新建会话集合、已接纳工作与事件分发器。
- 所有具体会话操作均以 `projectID + sessionID` 定位，复合请求包含这两个必填字段。分页 `page` 只包含受限页大小与续页位置；目录分页请求与返回游标见 `design-core`，排序规则见 `design-storage`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `sdk` | `Open(ctx, opts Options) (*App, error)` | 初始化依赖，不预热项目或会话 |
| `App` | `Close(ctx) error` | 全进程有序退出，共享一个截止时间 |
| `App` | `CreateProject(ctx, req CreateProjectRequest) (core.Project, error)` | 校验本地真实目录、路径归一和唯一性，初始启用 |
| `App` | `ListProjects(ctx, page) (core.ProjectList, error)` | 分页读取项目与归档区元数据，不实例化 |
| `App` | `GetProject(ctx, projectID) (core.Project, error)` | 查询单个项目资料 |
| `App` | `UpdateProject(ctx, projectID, req UpdateProjectRequest) (core.Project, error)` | 仅改名或状态，已绑定目录不可变 |
| `App` | `DeleteProject(ctx, projectID) error` | 无任何注册会话才允许级联清理 |
| `App` | `CreateSession(ctx, projectID, title) (core.Session, error)` | 仅启用项目，写库即登记本次创建，不打开实体 |
| `App` | `ListSessions(ctx, projectID, page) (core.SessionList, error)` | 按项目分页 |
| `App` | `SearchSessions(ctx, query, page) (core.SessionList, error)` | 跨项目标题检索或按 ID 定位 |
| `App` | `RenameSession(ctx, projectID, sessionID, expectedTitle, title) error` | 无需打开，核验归属并条件改名，成功发标题事件 |
| `App` | `SetSessionApprovalMode(ctx, projectID, sessionID, mode *core.ApprovalMode) error` | 已打开且项目启用，nil 恢复继承 |
| `App` | `OpenSession(ctx, projectID, sessionID) (OpenedSession, error)` | 唯一冷开入口；重复请求冲突，返回主首屏（`core.HistoryPage`）、成员摘要（`core.AgentSummary`）、审批及运行快照 |
| `App` | `CloseSession(ctx, projectID, sessionID) error` | 幂等等待关闭并注销，不删除数据 |
| `App` | `DeleteSession(ctx, projectID, sessionID) error` | 独占删除，先释放资源再清理历史和元数据 |
| `App` | `ReadHistoryPage(ctx, projectID, sessionID, agentID, before, limit) (core.HistoryPage, error)` | 只读已打开会话；before 为可空物理偏移 |
| `App` | `MainLogPath(ctx, projectID, sessionID) (string, error)` | 核验归属及日志存在性，缺失不创建 |
| `App` | `ResolveRevealPath(ctx, projectID, sessionID, rawPath) (string, error)` | 解析相对项目路径或任意本机绝对路径并核验存在性（命中工具转存目录时仍严格隔离至当前会话私有目录） |
| `App` | `SubmitUserInput(ctx, req SubmitUserInputRequest) (SubmitResult, error)` | 含两级 ID、Prompt、Model；接纳仅返回 RunID |
| `App` | `CompactSession(ctx, req CompactSessionRequest) (CompactResult, error)` | 在已打开且启用项目下的空闲会话中主动压缩主代理上下文并同步刷盘摘要，返回 `Changed` 与前后估算 Token |
| `App` | `StopRun(ctx, projectID, sessionID, agentID, runID) error` | 按精确身份取消提交或停止运行，不等待结算 |
| `App` | `ResolveApproval(ctx, decision ApprovalDecision) error` | 核验两级 ID、主代理、Run 及调用归属，委托单次裁决 |
| `App` | `ModelCatalog() core.ModelCatalog` | 冻结的公开模型目录，不含凭据 |
| `App` | `DefaultApprovalMode() core.ApprovalMode` | 启动期全局默认值 |
| `App` | `Subscribe(handler func(core.Event)) (unsubscribe func())` | 锁外投递不可变事件，幂等退订 |

## 3. 依赖契约

- B1 按 `contract-validation` 一次检查必填、UTF-8、长度、资源 ID、审批枚举、分页上限与游标基础范围。名称和搜索词规范化，正文保留缩进换行。失败不执行下层业务。定位文件相对路径默认锚定当前项目根目录、允许定位任意存在的本机路径，但命中工具转存根目录时仍经 `platform.ResolveInRoot` 隔离至当前会话私有目录，禁止跨会话定位。
- 遵循 `contract-events`、`contract-error-protocol`、`contract-history-jsonl`。`backend/core` 共享公开值类型（含 `core.AgentSummary` 与 `core.HistoryPage`）；`OpenedSession` 与 `ReadHistoryPage` 直接复用共享值类型，历史不暴露 `reasoning_state`。

## 4. 核心数据结构与状态不变量

- SDK 是唯一应用准入方。`App.mu` 短锁下原子检查未关闭并登记外部调用。接纳关闭、删除时，在调用可返回前登记独立执行者，计入退出排空；拒绝新调用后不能出现无人追踪的派发。只在临界区内变更内存状态。
- `projects` 只收录实际打开过会话的项目，按首次打开按需加载，直到删除或退出。App 维护按项目隔离的临时准入状态和 `createdSessions`，会话只注册在所属 Project 中。无全局会话反向索引。
- 首次实例加载、注册占位与项目状态写入不能交错发布旧值。按项目先取得短期操作资格，锁外 I/O，发布或撤销后归还。归档与删除须先取得排他资格，阻止新建、首次装载、登记和其他冲突变更，再检查已登记实例；有竞争即拒绝，不跨层持锁等待。
- 已打开操作只在原实例上取得准入，不重新查找替代实例。元数据操作以双坐标验证归属；手动改名将项目 ID、会话 ID 与原标题作为同一次更新条件，不预读。归属错误或记录不存在返回 `generic.not_found`，仅原标题过期返回 `request.conflict`。
- 宿主订阅表按快照锁外有序投递，业务事件携带两级身份。目录可接收没有活动页签的标题事件。

## 5. 关键流程与并发/异常边界

### 项目与会话

1. 项目路径在 B1 规范为绝对路径，解析 `EvalSymlinks` 并确认真实目录，用平台路径键判重。列表、详情、创建、改名、状态更新不实例化 Project。名称只存库；启用状态写库成功后发布给已存在的 Project。重新启用无需关闭只读会话。
2. 归档或删除对任意已注册会话（含 opening、空闲 open、closing、deleting）返回冲突，不主动停运。获准删除后先持久化归档，再遍历全部关联会话逐个清理。按稳定键推进，不用删除后会跳行的页码，也不重复取同一失败行。平级失败汇总，保留归档项目和失败记录以供重试；全成功才移除项目记录和实例。绝不删除用户代码目录。
3. 显式 Open 核验归属，按需取得 Project，先注册 opening 再装载。重复打开按占位状态返回冲突，不等待或复用首屏。SDK 组合值快照并通过 Coordinator 取实时状态。
4. 普通关闭由 SDK 传入同步停运回调，Session 排空后调用；Project 按原实例注销，整个流程完成才返回。重复关闭共享同轮结果，未打开直接成功。
5. 关闭与删除互斥，同类操作共享结果。已打开时走 Session 删除流程。未打开时仅设删除占位，不冷开；尚无 Project 时由 SDK 暂持该项目下的删除资格，禁止冲突登记，不为删除实例化项目。先核实归属，再触碰历史目录。
6. 停运或关句柄失败不继续。先删历史（缺失即成功），再删 SQLite 记录。文件删除失败保留数据库记录；数据库删除失败可能只剩空记录，两者均可重试。不持久化删除中状态，不承诺跨介质回滚。
7. `CloseSession`、`DeleteSession`、`DeleteProject` 接纳前响应请求取消，接纳后由应用上下文托管，调用方只取消自身等待，不撤销执行，不提前释放占位。状态查询和重试以实际结果为准。

### 提交与退出

- SDK 在取得 Session 短操作资格后检查共享 `Project.Active()`；归档拒绝提交、主动压缩和审批变更，允许读历史。元数据改名独立于打开，成功仅发标题事件。审批写入函数注入 Session，成功后由 Session 更新内存和发事件。两种修改的 RPC 均只返回错误。
- `SubmitUserInput` 直接调用 Coordinator，同步确认模型和独占槽位、冻结配置、登记任务后交付 RunID，释放短操作资格；拒绝同步返回错误。异步阶段及取消边界见 `design-run`，提交不会自动打开会话。
- `CompactSession` 完成 B1 校验（双坐标与可选 `Focus` UTF-8/长度并裁剪空白）并取得可写 Session 短操作资格后，调用 `Coordinator.StartCompaction` 同步核验模型并独占主槽，取得 `*CompactionOp` 后**立即释放 Session 短操作资格**（不阻塞会话关门排空），再在资格外调用 `op.Wait(ctx)` 等待完成：调用方取消或超时会同步取消后台摘要请求并映射为 `request_canceled` / `request_timeout`（已进入独立提交超时的刷盘操作不因调用方取消撤销）；会话关闭或应用退出触发的中止返回 `execution_cancelled`。
- 同步运行入口（`SubmitUserInput`、`CompactSession`、`StopRun`、`ResolveApproval`）统一经 `requestError` 将下层未编码的 `context.Canceled` / `context.DeadlineExceeded` 映射为 `request_canceled` / `request_timeout`，已编码业务错误原样保留。
- 退出共用 30 秒总预算：关外部准入 -> `Coordinator.Shutdown` 停止提交及主子任务并等待结算 -> 排空全部已接纳的外部调用、冷开及独立关闭/删除执行者 -> `Naming.Shutdown` -> 遍历各 Project 关闭剩余 Session -> 清理新建空会话 -> 关闭 SQLite、事件分发器和诊断资源。内部收尾不再走外部准入。
- 仅正常退出时检查本次创建集合（含从未打开者）。已删除跳过；无历史且标题为空才清理，单独改变审批不保留。先确认空且无标题，再清残留空目录并以空标题条件删除；检查出错保留数据。普通 Close 不清理。
- 互不依赖的清理失败继续收集；有主次时仅主错进入错误链。尚有使用者时不能强关句柄。预算用尽记录未完成阶段并返回 `request_timeout`，由宿主决定进程退出，恢复只在下次显式打开。

## 6. 代码落点

- 根路径：`backend/sdk/`。文件清单与职责见 `.architecture/directory.md`。

## 7. 关键取舍（前提与边界）

- 项目与会话双坐标使按项目隔离和目录事件路由直接可用，持久化归属不能由调用方声明替代。
- 仅 SDK 管理应用级准入，Session 管理自己的资源；退出等待已接纳工作而不只等待 Run。
