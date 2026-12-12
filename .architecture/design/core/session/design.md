---
id: design-session
layer: module
access: read-only
covers: [REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-TOOL-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-storage, design-hook]
read_when: 开发或修改会话 CRUD、打开/关闭/删除生命周期状态（opening/open/closing）、冷开未闭合恢复、历史分页读取、自动命名、内存审批覆盖或已打开会话 Session/Agent 资源容器时读取。
---

# 会话领域与资源管理（`session`）设计

## 1. 职责与非职责

- **负责**：
  - 作为会话核心领域管理者 `Service`：统一负责会话的创建、查询、列表、全局搜索、重命名、首条输入自动命名（绝不覆盖手动标题）、打开、关闭、删除、历史分页读取、单会话审批模式覆盖以及发起用户输入（含 `BeforeUserInput` 钩子改写与二次非空校验）；项目维度的会话创建/列表/更新/删除由上层 `backend/sdk` 校验归属后调用本服务执行。
  - 在会话冷加载（`Open`）期间承接 `storage/session.OpenSession` 返回的未闭合 `UnfinishedRun`（主代理与历史子代理）：按领域规则合成未闭合工具调用的 `tool_interrupted` 回执、汇总未完结 Run 的轮数/请求数/工具步数/用量并构造中断态 `run_summary`，调用 `SessionLog.AppendBatchAndSync` 原子补写并刷新主代理首屏与各 Agent 累计摘要。
  - 维护已打开会话表与显式生命周期状态（`opening` / `open` / `closing`），在关闭/删除期间直接拒绝重复打开或新提交，彻底消除同一会话的开/关/删与提交竞态，无需按 `sessionID` 维护阻塞排队锁。
  - 提供零互斥锁的已打开内存会话容器 `Session` 与主/子统一的 `Agent` 摘要结构：持有 `storage/session.SessionLog` 句柄、随打开载入内存的 `approvalMode` 覆盖、统一封装“先落盘拿到物理偏移，再发射 `history_appended`”以及按需历史上下文与分页读取。
- **不负责**：
  - 不承担 ReAct 模型循环、主 Run 占槽、主子代理并发调度或汇报队列（归属 `backend/internal/core/run/`，通过 3 方法最小端口 `RunCoordinator` 解耦）。
  - 不缓存模型上下文切片（无 `contextRecords`）、不缓存 `title` 或 `committedOffset`、不存储进行中的 `status` 与 `RunStats`。
  - 不做 `B1` 外部入参格式校验（归属 `backend/sdk/`），不直接实现 SQLite SQL、JSONL 编解码或物理半行截断（归属 `storage/session`）。

## 2. 对外接口

### 构造与装配依赖

- `NewService(deps Dependencies) *Service`
  - 注入依赖：`SessionStore *sessionstorage.Store`（SQLite 会话元数据与 JSONL 冷加载）、`ProjectStore projectstorage.Store`（校验项目 `active` 状态与目录路径）、`DefaultApprovalMode core.ApprovalMode`（启动期只读全局默认审批模式，供 `Open` 计算有效模式与 `SetApprovalMode` 填充 `globalMode`）、`Runs RunCoordinator`（极薄 3 方法执行调度端口，由 `run.Coordinator` 实现）、`Hooks *hook.Dispatcher`（`BeforeUserInput` 扩展点）、`Emitter`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Service` | `Create(ctx, projectID, title) (core.Session, error)` | 校验所属项目处于 `active` 后创建会话目录、空主日志与 SQLite 记录 |
| `Service` | `Get(ctx, sessionID) (core.Session, error)` | 读取单条会话元数据（供上层归属校验与会话查询，仅查 SQLite，不读 JSONL） |
| `Service` | `ListByProject(ctx, projectID, limit) ([]core.Session, error)` | 按最近活跃时间倒序查询项目下会话列表（仅查 SQLite） |
| `Service` | `Search(ctx, query, limit) ([]core.Session, error)` | 按关键字搜索会话元数据列表 |
| `Service` | `Rename(ctx, sessionID, expectedTitle, newTitle) (core.Session, error)` | 条件改名，标题并发过期返回 `request.conflict`，成功后推 `session_title_changed` |
| `Service` | `Open(ctx, sessionID) (OpenedSession, error)` | 复用已 `open` 的 `*Session` 或以 `opening` 占位冷加载、完成未闭合 Run 业务补齐落盘并构造 `*Session`，返回首屏分页、主/子 Agent 摘要、有效审批模式与运行态快照；处于 `opening`/`closing` 时返回 `request.conflict` |
| `Service` | `Close(ctx, sessionID) error` | 标记会话进入 `closing` 后锁外调 `Runs.StopSession` 停完主/子 Run、刷盘关闭 `SessionLog` 并移除条目；未打开时幂等返回 `nil`，处于 `opening`/`closing` 或存在在途提交时返回 `request.conflict` |
| `Service` | `Delete(ctx, sessionID) error` | 标记会话进入 `closing`（未打开时亦占位防中途重开），锁外停运并关闭 `SessionLog`（若已打开），再调用存储层先删 SQLite 记录后删历史目录并移除条目 |
| `Service` | `ReadHistoryPage(ctx, sessionID, agentID, before, limit) (HistoryPage, error)` | 优先复用已打开会话的 `SessionLog.ReadBackward`，返回带工具配对对齐的倒序历史页 |
| `Service` | `SetApprovalMode(ctx, sessionID, mode *core.ApprovalMode) (ApprovalState, error)` | 写 SQLite `approval_mode` 后同步原子更新已打开会话的内存覆盖，并推 `session_approval_updated` |
| `Service` | `SubmitUserInput(ctx, req SubmitRequest) (StartRunResult, error)` | 确保会话处于 `open`（处于 `closing` 直接返回 `request.conflict`），执行 `BeforeUserInput` 钩子并补检改写后非空 UTF-8、首条输入自动命名，随后调用 `Runs.StartMainRun` 启动主任务 |
| `Service` | `CloseAll(ctx) error` | 应用退出阶段（在 `run.Coordinator.Shutdown` 停完全部 Run 后）逐一刷盘关闭所有已打开 `SessionLog` |
| `Session`（供 `run` 消费） | `ID / ProjectID / ProjectPath / Primary / Subagents / ApprovalMode / RegisterSubagent` | 暴露静态坐标、统一主/子 `*Agent` 视图、纯内存审批覆盖读取与主 Run 串行登记新子代理 |
| `Session`（供 `run` 消费） | `AppendHistory / AppendHistoryAndSync / ReadContextHistory` | 单写者写盘回填物理偏移并推 `history_appended`；按需从文件尾扫至最近 `summary` 构建模型上下文历史 |
| `Agent`（供 `run` 消费） | `ID / Header / Totals / LastOutcome / RecordSettlement` | 主子统一 Agent 身份与原子 `lastResult` 摘要读写 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/storage/session`、`backend/internal/storage/project`、`backend/internal/core/run/hook`（仅 `BeforeUserInput`）。
- 依赖最小执行端口 `RunCoordinator`（`StartMainRun`、`StopSession`、`ActiveSnapshot`），**不反向导入 `backend/internal/core/run`**，彻底保持无环 DAG。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-events`（`history_appended`、`session_title_changed`、`session_approval_updated`）、`contract-validation`（Hook 改写后动态二次校验）。

## 4. 核心数据结构与状态不变量

- **显式会话生命周期状态不变量（`opening` / `open` / `closing`）**：
  - `Service` 仅持一把极短 `mu sync.Mutex` 保护内存条目表 `entries map[string]*sessionEntry`（字段含 `state`、`sess *Session` 与在途提交计数 `submitting int`）；
  - 处于 `opening` 或 `closing` 时，同一 `sessionID` 的 `Open`、`Close`、`Delete`、`SubmitUserInput` 立即快速返回 `request.conflict`，绝不持锁阻塞等待，也杜绝关闭/删除中途被重开或新拉起 Run；不同会话互不干扰。
- **`Session` 零互斥锁与单写者不变量**：
  - `Session` 内部无 `commitMu` 与 `dataMu`：磁盘写由“单 Agent 任意时刻至多 1 条活跃 Run 独占写盘”保障；
  - `approvalMode` 采用 `atomic.Uint32`（`0=inherit | 1=ask | 2=auto | 3=bypass`），随 `Open` 载入内存，`SetApprovalMode` 写库成功后同步更新，审批路径零 SQLite 查询；
  - 主代理与子代理共用同一 `Agent` 结构（`ID`、`Header`、`lastResult atomic.Pointer[AgentLastResult]`），仅缓存末条 `run_summary` 的 `Outcome` 与累计 `Totals`；`subagents` 为 `atomic.Pointer[[]*Agent]`，仅主 Run 串行登记子代理时复制追加。
- **自动命名不覆盖不变量**：仅当会话当前标题为空时，在首条有效用户输入提交时取规范化摘要作为自动标题并通过条件更新写入 SQLite；用户手动改名后绝不再被自动标题覆盖。
- **先落盘后推送不变量**：`AppendHistory` / `AppendHistoryAndSync` 必须先完成 `SessionLog` 写盘并回填物理 `Offset`，过滤 `reasoning_state` 后才发射 `history_appended`；写盘失败绝不发射事件。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 打开：`短锁检查 entries[sessionID]（open 直接复用；opening/closing 返回 request.conflict；缺失则占位 opening） -> 锁外读 SQLite 元数据、项目路径并调用 storage/session.OpenSession 冷加载 -> 若 MainUnfinished 或任意 Subagents[i].Unfinished 非空，由本层按领域规则计算工具中断回执与中断态 run_summary，经 SessionLog.AppendBatchAndSync 原子落盘并刷新主代理首屏与对应 Totals -> 构造 *Session -> 短锁切换为 open（失败关闭 SessionLog 并清除占位） -> 聚合 Runs.ActiveSnapshot 返回 OpenedSession`；
  - 提交：`确保已打开 -> 短锁校验 state == open 并递增 submitting -> 锁外校验项目 active、执行 BeforeUserInput 管道并校验改写结果非空 UTF-8、空标题自动命名、调用 Runs.StartMainRun(ctx, session, req) 占位启动 -> defer 短锁递减 submitting，立即返回 { RunID, StartedAt }`；
  - 关闭/删除：`短锁校验状态并切为 closing（若存在在途 submitting 或已处于 opening/closing 则返回 request.conflict；Delete 对未打开会话亦占位 closing） -> 锁外执行 Runs.StopSession(ctx, sessionID) 等主/子退出与 session.close(ctx) 刷盘关句柄（删除时再调用 storage/session.Delete 先删 SQLite 后删目录） -> 短锁移除条目`。
- **并发与锁边界**：`Service.mu` 仅保护极短内存状态切换与计数增减，**严禁持锁执行任何文件/SQLite I/O、Hook 或 `Runs.StopSession` 等待**；不同会话操作完全并发互不阻塞。
- **失败与异常边界**：
  - `BeforeUserInput` 返回错误归类 `generic.internal_error` 且不写历史、不启动 Run；改写后为空或非法 UTF-8 同样拒绝；
  - 条件改名冲突返回 `request.conflict`；项目非 `active` 拒绝创建与提交并返回 `project.invalid`；历史损坏或不兼容版本原样透传 `storage.corrupted` / `storage.incompatible_version` 并保留原文件不动。

## 6. 代码落点

- 根路径：`backend/internal/core/session/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（以显式 `opening/open/closing` 状态快速拒单替代每会话阻塞排队门禁）**：前端关闭/删除期间本就禁用交互，后端通过极短 `mu` 维护显式 `closing` 状态并快速返回 `request.conflict`，既能彻底防住关闭/删除间隙重开或双开，又省去按 `sessionID` 维护的引用计数锁表与跨层锁序心智负担；同时将已打开会话容器与会话核心管理收拢在单一 `internal/core/session` 包内，经 3 方法端口 `RunCoordinator` 与 `run` 无环解耦。
- **取舍 2（彻底取消内存 `contextRecords` 缓存，以 JSONL 为唯一历史真相源）**：避免双份历史同步漂移，每轮通过 `ReadContextHistory` 从 OS Page Cache 尾扫直建，保证热运行与冷重启 100% 同构。
- **取舍 3（`Session` 零互斥锁 + 内存 `approvalMode`）**：以单写者 `atomic` 不可变发布消除数据面锁与死锁可能，同时让审批路径无需每次查询 SQLite。
- **取舍 4（崩溃未完结 Run 的统计与闭合计算归属 `core/session`）**：冷加载时由存储层仅负责物理 `RecoverTail` 与未闭合片段扫描，本层统一执行工具中断闭合、增量统计汇总与 `run_summary` 补写，确保业务口径不泄漏至持久化存储层。
