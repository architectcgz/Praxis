---
id: design-session
layer: module
access: read-only
covers: [REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-TOOL-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, contract-validation, design-core, design-storage]
read_when: 涉及实体生命周期、在途保护、冷开恢复、审批发布、Agent 名册或历史访问时读取。
---

# 会话运行实体与 Agent（`session`）设计

## 1. 职责与非职责

- `Session` 持有一次打开期间的资源，管理自身准入、排空、历史恢复、主子 Agent 名册和审批覆盖。切换页签不释放资源，不做空闲回收。
- 项目持有会话注册表。SDK 编排元数据操作和调度，Coordinator 独占主任务，自动命名归 Naming。会话不持有调度器、Hook、标题、上下文或历史游标缓存。

## 2. 对外接口

### 构造与装配依赖

- `session` 定义最小 `Project` 接口。SDK 用所属项目、会话 ID、启动配置中的主代理名及全局审批模式、历史存储、事件出口和按实例注销回调构造会话；只把必要的元数据值传入装载流程。
- `New` 仅构造 `opening` 实体，`NewDeleting` 仅构造删除占位。先注册再装载，未就绪时不得访问运行资源。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Project` | `ID() string` | 稳定项目身份 |
| `Project` | `Path() string` | 已绑定目录 |
| `session` | `New(project Project, id string, deps Dependencies) *Session` | 分配一次冷开实例 |
| `session` | `NewDeleting(id string, onDeregister func(*Session)) *Session` | 仅占用删除身份，无日志和 Agent |
| `LifecycleOp` | `IsLeader() bool` | 判断当前调用方是否为本次关闭或删除的唯一执行者 |
| `LifecycleOp` | `Run(ctx) error` | 由唯一执行者在应用托管上下文中完成释放、清理与按实例注销并唤醒等待者 |
| `LifecycleOp` | `Wait(ctx) error` | 在调用方上下文下等待本次操作完成，调用方取消仅结束自身等待 |
| `Session` | `Open(ctx, meta core.Session) (Snapshot, error)` | 装载和恢复，返回含 `core.AgentSummary`、`core.HistoryPage` 与审批值快照的只读快照 |
| `Session` | `ID() string` | 会话身份 |
| `Session` | `ProjectID() string` | 来自所属项目（仅适用于已打开会话实例） |
| `Session` | `ProjectPath() string` | 来自所属项目，不复制项目配置（仅适用于已打开会话实例） |
| `Session` | `ConflictReason() string` | 返回当前生命周期冲突原因码，供项目登记拒绝重复占位 |
| `Session` | `Acquire() (release func(), err error)` | 只给 open 实例登记短操作，调用方在所有出口释放一次 |
| `Session` | `BeginInputCommit() error` | 本次用户消息进入写入与关门的先后判定点 |
| `Session` | `StartClose(stopRuns func(context.Context) error) (*LifecycleOp, error)` | 接纳关闭请求并返回执行/等待句柄 |
| `Session` | `Close(ctx, stopRuns func(context.Context) error) error` | 同步执行或等待会话关闭完成（供应用退出等同步路径调用） |
| `Session` | `StartDelete(stopRuns func(context.Context) error, remove func(context.Context) error) (*LifecycleOp, error)` | 接纳删除请求并返回执行/等待句柄，资源释放成功后才执行持久化清理；不调用公开 Close |
| `Session` | `Primary() *Agent` | 主代理 |
| `Session` | `RegisterSubagent(ctx, agentID, header, directive) (*Agent, core.HistoryEntry, error)` | 先同步落盘子代理首条委派指令，再原子登记子代理进名册 |
| `Session` | `ApprovalMode() core.ApprovalMode` | 审批点读取有效模式，继承时返回全局值 |
| `Session` | `SetApprovalMode(ctx, mode, save) error` | 单写者调用持久化函数后发布内存值及审批事件 |
| `Session` | `ReadHistoryPage(ctx, agentID, before, limit) (core.HistoryPage, error)` | 已打开会话的展示分页，覆盖懒打开到读取结束的整个区间 |
| `Session` | `ReadContextHistory(ctx, agentID) ([]core.HistoryEntry, error)` | 回扫模型上下文，保留同源续传状态 |
| `Session` | `AppendHistory(ctx, agent, runID, entry) (core.HistoryEntry, error)` | 追加普通事实，回填真实偏移并投影事件 |
| `Session` | `AppendHistoryAndSync(ctx, agent, runID, entry) (core.HistoryEntry, error)` | 同步提交用户输入、空闲主动压缩独立摘要或终态汇总 |
| `Agent` | `ID() string` | 不可变身份 |
| `Agent` | `Header() core.HistoryHeader` | 身份头值拷贝 |
| `Agent` | `HasHistory() bool` | 报告是否已存在已落盘的业务历史记录 |
| `Agent` | `Totals() core.AgentTotals` | 最近已刷盘的累计值 |
| `Agent` | `RecordSettlement(outcome, totals)` | 只在冷开恢复或结算刷盘成功后整体发布 |
| `Agent` | `RecordTotals(totals core.AgentTotals)` | 仅在空闲主动压缩摘要落盘成功后原子刷新累计值并保持原 `outcome` 不变 |

## 3. 依赖契约

- 消费 `core` 与 `storage/history`，接收只在本次操作内有效的回调。遵循 `contract-history-jsonl`、`contract-events`、`contract-validation`、`contract-error-protocol`。
- 内部快照只传值，直接复用 `core.AgentSummary` 与 `core.HistoryPage`；公开返回由 SDK 组合。审批快照显式声明全局、覆盖和生效模式，事件另行构造，不匿名嵌入事件载荷。

## 4. 核心数据结构与状态不变量

- 每个实体一把短锁，保护状态、装载完成信号、短操作计数、单次关闭或删除结果、审批变更准入和普通 `[]*Agent` 名册。锁内不执行 I/O、Hook、外部回调或等待。
- `atomic.Uint32` 存储审批覆盖（继承、ask、auto、bypass）；读不查库。每个 Agent 用 `atomic.Pointer[agentLastResult]` 发布不可变的终态与累计值，组合快照只读一次指针。
- 主 Run 串行登记成员；每个 Agent 的正式运行只由自己的 Run 写；主消息提交、空闲主动压缩与正式运行通过同一主槽串行交接。长期任务不占短操作计数，已接纳任务的结算和日志访问在关门后仍可完成，直至停运回调返回。

| 当前状态 | Open | Close | Delete | 新增运行期操作 |
| --- | --- | --- | --- | --- |
| 无实例 | 注册 opening | 成功 | 仅占位 deleting | 拒绝，不隐式打开 |
| opening | 冲突 | 转 closing，等待装载 | 冲突 | 拒绝 |
| open | 冲突 | 转 closing | 转 deleting | 可接纳，写操作再受共享项目状态约束 |
| closing | 冲突 | 等待同次关闭 | 冲突 | 拒绝 |
| deleting | 冲突 | 冲突 | 等待同次删除 | 拒绝 |

## 5. 关键流程与并发/异常边界

### 打开与冷恢复

1. 验证归属后加载主日志首屏与子代理探针。无历史时使用 `Config.Agents.Primary().Name` 和会话创建时间构造主身份；非空文件以既有头为准。空会话不创建文件。
2. 逐 Agent 按 `contract-history-jsonl` 补齐未闭合片段：未配对调用的中断回执和中断汇总同批刷盘，更新累计并刷新主首屏。不调用模型或 Hook。归档限制业务写入，不阻断必要的冷恢复。
3. 短锁检查装载归属。仍在 opening 才发布 open 和快照；已进入 closing 则通知关闭方接管，不发布可用快照，打开方收到冲突。装载失败释放已取得的资源并通知等待方；有关闭方时由其统一注销，否则由打开方按实例身份移除。

### 准入与收尾

- 检查 open 与增加在途数在同一临界区完成。保护快照组装、分页、审批写入和向 Coordinator 交付任务的短区间；归零唤醒排空方。提交交付结束后由主槽负责后续生命周期。
- `BeginInputCommit` 在状态锁内确认仍 open，锁外由 Coordinator 仲裁停止与写入。关门先发生则不能开始写入；已获准的写入必须通过停运回调等待结果和收尾。禁止用无保护的状态预读代替此判定。
- 同一会话只接纳一个审批更新：登记在途与写者 -> 锁外 `save` 写 SQLite -> 原子更新 -> 发布 `session_approval_updated` -> 释放。竞争写返回 `request.conflict`；写失败不改变内存、不发事件。
- 关闭或删除的唯一执行者先关门，等待装载与短操作排空，再执行 `stopRuns` 等主子任务退出，最后关闭日志。未打开会话的删除直接调用 `remove`。关闭只释放资源，删除在删除占位下先删历史后删元数据。两者绝不互相升级。
- SDK 托管执行者和等待者的分离：操作使用应用管理的上下文，同类等待者共享该轮结果，调用方取消只结束自己的等待。SDK 配合 Project 完成按身份注销后才通知外部完成；不得让旧回调移除重开实例。
- 停运失败且资源仍有效时恢复 open 并停止删除。日志关闭失败不得复用失效句柄、不得删除数据；资源已释放时注销实例，持久化清理失败保留元数据供重试。主错误独占错误链，清理错误另记诊断。
- 追加成功才回填 `Offset`；对外分页与事件过滤 `reasoning_state`。运行中的用户消息事件必须绑定本次 RunID；空闲主动压缩独立摘要允许空 RunID；写失败不发追加事件。

## 6. 代码落点

- 根路径：`backend/internal/core/session/`。文件清单与职责见 `.architecture/directory.md`。

## 7. 关键取舍（前提与边界）

- 关门排空保护多步句柄使用，停运独立于短操作计数，避免关闭等待自己要取消的任务。
- 名册成员查询在短锁内完成，不向外暴露可变子代理切片；结算值与审批值独立发布，不给每项业务另设互斥锁。
