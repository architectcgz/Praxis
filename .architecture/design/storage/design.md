---
id: design-storage
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-validation, design-core]
read_when: 项目和会话共库、元数据分页、历史文件延迟创建、首尾探针、物理恢复及删除时读取。
---

# 统一元数据与历史存储（`sqlite`、`history`）设计

## 1. 职责与非职责

- `storage/sqlite` 独占一个应用数据库的连接与结构，管理项目和会话元数据、分页、搜索、条件更新与删除。
- `storage/history` 管理 Agent 追加日志，内部实现 JSONL 行读写、反向分页、跨 Agent 并行轻量统计扫描和物理修复。不导出通用行文件接口，两个包互不依赖。
- 不管理任务、会话准入、自动命名、未闭合运行的业务统计或跨介质删除顺序。

## 2. 对外接口

### 构造与装配依赖

- bootstrap 以 `config.DataRoot` 对应的用户数据根装配 `sqlite.Database` 与 `history.Store`。SDK 统一安排关闭，历史句柄归具体 Session。
- SQLite 只在文件缺失时初始化。History 创建存储对象不创建会话目录；底层使用标准库缓冲读写、定位读取与 JSON 编解码。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `sqlite` | `Initialize(ctx, root) error` | 仅缺库时在同目录建临时库，建表、关闭并安全安装，不覆盖已有库 |
| `sqlite` | `Open(ctx, root) (*Database, error)` | 以 `mode=rw` 打开已存在的库并验证版本、表及必需列 |
| `Database` | `Close(ctx) error` | 上层排空后关闭连接 |
| `Database` | `CreateProject(ctx, value) error` | 规范化目录键唯一，重复注册返回冲突 |
| `Database` | `ListProjects(ctx, page) (core.ProjectList, error)` | 仅取一页目录，隔离可识别的单条异常 |
| `Database` | `GetProject(ctx, projectID) (core.Project, error)` | 按主键读取元数据 |
| `Database` | `UpdateProject(ctx, projectID, req) (core.Project, error)` | 只更新名称、状态及时间，不改变绑定目录 |
| `Database` | `DeleteProject(ctx, projectID) error` | 仅在无关联会话时删除元数据 |
| `Database` | `CreateSession(ctx, value) error` | 事务内插入会话并刷新所属项目活跃时间，不访问日志 |
| `Database` | `GetSession(ctx, projectID, sessionID) (core.Session, error)` | 核验归属，未命中返回 generic.not_found |
| `Database` | `ListSessions(ctx, projectID, page) (core.SessionList, error)` | 按项目分页，不读历史；以 PageRequest 的时间与 ID 续查 |
| `Database` | `SearchSessions(ctx, query, page) (core.SessionList, error)` | 按标题或会话 ID 检索，结果含项目 ID |
| `Database` | `UpdateTitle(ctx, projectID, sessionID, expectedTitle, title, at) error` | 条件改名，不返回拼装的旧快照 |
| `Database` | `SetApprovalMode(ctx, sessionID, mode, at) error` | 写覆盖或用 NULL 恢复继承，失败不发布 |
| `Database` | `DeleteSession(ctx, projectID, sessionID) error` | 按归属删除会话记录，不操作目录 |
| `Database` | `DeleteUntitledSession(ctx, projectID, sessionID) error` | 退出清理时附加空标题条件，未命中跳过 |
| `history` | `New(root) *Store` | 定位历史根和尾部备份目录 |
| `Store` | `OpenSession(ctx, sessionID, mainAgentID) (*LoadedSession, error)` | 主首屏、子探针、未闭合片段与日志持有者 |
| `Store` | `MainLogPath(sessionID) string` | 计算主日志路径，查询不创建文件 |
| `Store` | `IsEmptySession(ctx, sessionID) (bool, error)` | 无历史事实才为空；不可读或不能确认时返回错误 |
| `Store` | `Delete(ctx, sessionID) error` | 删除应用内该会话目录，缺失即成功，不接收代码目录 |
| `SessionLog` | `Append(ctx, agentID, header, entry) (int64, error)` | 首次写入时创建文件与头，返回业务行偏移 |
| `SessionLog` | `AppendAndSync(ctx, agentID, header, entry) (int64, error)` | 单条同步提交 |
| `SessionLog` | `AppendBatchAndSync(ctx, agentID, entries) ([]int64, error)` | 同一日志恢复补写，未常驻的句柄用完关闭 |
| `SessionLog` | `ReadContextHistory(ctx, agentID) ([]core.HistoryEntry, error)` | 按摘要与保留偏移组装上下文历史 |
| `SessionLog` | `ReadBackward(ctx, agentID, before, limit) (core.HistoryPage, error)` | 只读分页，校验物理边界并对齐工具配对 |
| `SessionLog` | `OpenAgentLogFile(ctx, agentID) error` | 懒打开已发现的历史成员日志，读操作不创建文件 |
| `SessionLog` | `Close(ctx) error` | 刷盘并关闭已登记句柄，幂等返回关闭结果 |

## 3. 依赖契约

- `contract-history-jsonl` 定义磁盘记录、游标、刷盘与恢复，`contract-validation` B3 定义磁盘边界，`contract-error-protocol` 定义错误分类。共享模型复用 `core`，路径安全依赖 `platform`。

## 4. 核心数据结构与状态不变量

### SQLite：`~/.praxis/praxis.db`

| 表 | 列与约束 |
| --- | --- |
| `projects` | `id` 全局主键，`name`、规范化 `path`（按平台 `PathKey` 唯一）、`state`（active/archived）、`created_at`、`updated_at` |
| `sessions` | `id` 全局主键，`project_id` 关联项目，`title` 默认空串、`state`（active/archived）、可空 `approval_mode`、`created_at`、`updated_at` |

- 时间统一 UTC，整数纳秒。项目、项目内会话和全局搜索均以 `updated_at DESC, id ASC` 稳定排序，分页仅取所需元数据；项目内索引以 `project_id` 开头。续页条件为时间更早或同时间且 ID 更大；以本页末项产生下一游标。路径键与平台大小写规则一致。
- 项目归属固定，不通过数据库级联绕过文件清理；不存运行期标志、标题来源、历史存在标记或用量副本。标题条件写使用 `WHERE id=? AND title=? AND project_id=?`，未命中仅在同一项目查询存在性，区分 `generic.not_found` 和 `request.conflict`。
- 只使用目标库格式，不导入、迁移或清除其他数据。验证通过后启用 WAL，逐连接启用外键约束。已有空库、损坏、缺表或不兼容都不得当首次启动；保留现场并拒绝就绪，无重建入口。
- `projects` 与 `sessions` 均作为 B3 持久化反序列化唯一校验入口：逐行以原始 `any` 承接列值并做严格类型断言（`string`/`int64`，仅 `sessions.approval_mode` 允许 `nil` 或 `string`），单遍完成资源 ID（`platform.ValidResourceID`）、有效 UTF-8 与禁控制字符、规范化绝对路径及 `path_key` 一致性、枚举 `.Valid()` 与正数时间戳校验；任意列类型或行值非法均返回 `storage.corrupted`，与 `generic.not_found` 及 I/O 错误严格分离。

### 历史：`~/.praxis/sessions/<sessionID>/agents/<agentID>.jsonl`

- 新建、空会话打开、查看、改名和审批变更不建日志。目录缺失或主文件缺失表示没有相应历史，不能跳过仍存在的其他 Agent；零字节无记录。未知 Agent 与已有成员空历史不同。
- 首次业务追加才建目录和文件，头与首条事实合批。读取既有文件拒绝链接、非法版本和损坏完整行，权限错误不能解释为空。
- `storage/history` 作为 JSONL 持久化反序列化唯一 B3 校验入口：校验整行有效 UTF-8、首行 `agent_meta` 版本兼容（`version != 1` 直接返回 `storage.incompatible_version`）、严格单行 JSON 解码（`DisallowUnknownFields` 且拒绝尾随数据）、5 类业务记录及 `ContentBlock` 跨字段与角色约束单遍核验（复用 `core` 枚举 `.Valid()` 与 `ReasoningState.Validate()`），并对全部 3 处持久化 `Failure` 落点执行按 `contract-error-protocol` 分组及逐错误码的 `Params` 白名单与值类型/范围校验（`tool_result.error` 仅允许组 D 8 个工具错误码，`error.error` 与 `run_summary.error` 仅允许组 C 9 个执行错误码，JSON 数字校验为合法区间内精确整数，字符串校验非空、有效 UTF-8、无控制字符且长度受限），任意违背返回 `storage.corrupted` 并保留原文件不动。

## 5. 关键流程与并发/异常边界

1. 主日志与全部历史子代理在 `OpenSession` 中以有界并发（上限 8）并行装载：主日志存在才打开，先读首屏并按需仅对 `[headerEnd, NextCursor)` 区间以行首 `kind` 快速过滤补扫统计、沿游标续扫未闭合片段；子日志以单次只读句柄按序核验首行头及版本、按需修复尾部半行、探测末行并顺扫前置已结算增量累加 `Totals`，末行非结算边界（`run_summary` 或带 `compaction` 的独立 `summary`）时在同一只读句柄上向左倒扫未闭合片段后立即关闭句柄。`UnfinishedRun` 按时间顺序提供片段及前置累计 `PrevTotal`，由 Session 计算补写并刷新结果。
2. `SessionLog` 短锁仅维护索引，每个 Agent 独立串行读、写、刷盘和关闭。首次创建与已有文件打开语义分离。64 KiB 反扫块允许单行跨块；按偏移点读及 `before` 行边界规则见历史契约。
3. 追加或同步失败回退至写前偏移，回退失败停用该句柄并保留诊断。仅成功后向上交付偏移。首写和结算由调用方提供独立提交上下文。
4. 仅隔离可单独识别的异常项目行。整库不可用、查询失败、兼容性和权限问题必须显式返回，不能伪造空页。可重试删除不假设文件系统与数据库共享事务。

## 6. 代码落点

- 根路径：`backend/internal/storage/sqlite/` 与 `backend/internal/storage/history/`。文件清单与职责见 `.architecture/directory.md`。

## 7. 关键取舍（前提与边界）

- 两张关联表共享一个连接生命周期与事务边界；库级故障由用户处理，不自动覆盖原始数据。
- 无历史文件按空处理，无法区分从未发送与外部移除。文件与元数据分别清理，保留可重试入口。
