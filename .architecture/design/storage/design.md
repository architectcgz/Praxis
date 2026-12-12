---
id: design-storage
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-validation, design-core]
read_when: 开发或修改本地项目存储、SQLite 会话元数据、JSONL 历史读写、冷开探针或分页时读取。
---

# 持久化存储（`storage`）设计

## 1. 职责与非职责

- **负责**：
  - 按独立存储边界拆分对外能力，严禁由上层 `sdk` 或核心域直接操作磁盘文件，也不设多余的总管聚合壳：
    - `storage/project`：管理 `.praxis/projects/<projectID>/project.json` 的原子写、目录扫描读取（单文件损坏隔离）与元数据目录删除；
    - `storage/session`：管理 `.praxis/sessions.db`（SQLite 会话元数据初始化/打开与读写）及 `.praxis/sessions/<sessionID>/agents/<agentID>.jsonl` 的编解码、日志句柄、物理半行恢复、分页、历史子代理首尾轻量探针与未闭合片段扫描；
    - `storage/jsonl`：提供零业务语义的字节行追加、O(1) 物理尾行修复、单次打开首尾行读取与 64 KiB 块缓冲反向读取/扫描原语。
- **不负责**：
  - 不感知运行期状态机、不构造运行态 `session.Session`（仅返回加载后的日志句柄与纯快照数据，严禁反向依赖 `core/session`、`core/run` 或 `sdk`）。
  - 不承担崩溃未完结 Run 的业务统计计算、中断工具回执合成或 `run_summary` 构造（归属 `core/session` 业务层在冷加载后计算并调用 `SessionLog.AppendBatchAndSync` 原子补写）。
  - 不在内存中长期缓存项目列表或会话历史正文，不维护跨日志双写的 SQLite 用量计数。
  - 不执行旧版历史格式自动迁移；`session.Open` 不承担创建数据目录、隐式新建数据库或执行建表 DDL 的职责（由上层启动阶段显式初始化）。

## 2. 对外接口

### 构造与装配依赖

- `project.New(projectsRoot string) Store`（`storage/project`）：对外暴露 `project.Store` 接口并隐藏私有文件存储实现，独立无连接，无 `Close`，零 SQLite/JSONL 依赖。
- `session.Initialize(ctx, dataRoot string) error`（`storage/session`）：由上层启动初始化阶段显式调用；仅在 `sessions.db` 缺失或为空文件时通过临时库建表后原子安装（含 WAL 与 `sessions` 表结构），已有非空文件时原样返回（不建 `dataRoot` 目录）。
- `session.Rebuild(ctx, dataRoot string) error`（`storage/session`）：清理残留 `-wal`/`-shm` 并经临时库原子替换重建全新 `sessions.db`（不留旧库备份）。
- `session.Open(ctx, dataRoot string) (*Store, error)`（`storage/session`）：严格以 `mode=rw` 打开已存在的 `sessions.db` 并通过只读查询验证目标字段可读取，独立持有 SQLite 连接与日志根目录路径，应用退出时调用 `Close`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `project.Store` | `Get(ctx, projectID) (core.Project, error)` | 读取单个项目 `project.json`；缺失返回 `generic.not_found`，损坏透传 `storage.corrupted` |
| `project.Store` | `List(ctx, limit) (core.ProjectList, error)` | 扫描项目目录，分别返回正常项目与单文件损坏清单，保留损坏原文件不动 |
| `project.Store` | `Save(ctx, core.Project) error` | 通过同目录临时文件写盘、刷盘并原子替换写入 `project.json` |
| `project.Store` | `Delete(ctx, projectID) error` | 仅移除 `.praxis/projects/<projectID>/` 元数据目录，绝不触碰 `project.Path` |
| `session` | `Initialize(ctx, dataRoot) error` | 在 `sessions.db` 缺失或 0 字节空文件时经临时库初始化 WAL 与 `sessions` 表/索引后原子安装，已有非空文件时原样返回；不创建 `dataRoot` |
| `session` | `Rebuild(ctx, dataRoot) error` | 清理残留 `-wal`/`-shm` 并经临时库原子替换重建全新 `sessions.db`（含 WAL 与表/索引） |
| `session` | `Open(ctx, dataRoot) (*Store, error)` | 以 `mode=rw` 打开已存在的 `sessions.db`、设置连接级 PRAGMA 并以只读查询验证 `sessions` 目标字段可读取；文件缺失返回 `generic.not_found`，篡改/损坏/缺表缺列返回 `storage.corrupted` |
| `session.Store` | `Close(ctx) error` | 关闭底层 SQLite 连接 |
| `session.Store` | `Create(ctx, core.Session) error` | 创建会话日志目录、0 字节主日志并插入 SQLite 元数据记录 |
| `session.Store` | `Get(ctx, sessionID) (core.Session, error)` | 读取单条会话元数据（仅查 SQLite，不读 JSONL） |
| `session.Store` | `ListByProject(ctx, projectID, limit) ([]core.Session, error)` | 按最近活跃时间倒序查询项目下会话列表（仅查 SQLite） |
| `session.Store` | `Search(ctx, query, limit) ([]core.Session, error)` | 按关键字检索会话元数据列表（仅查 SQLite） |
| `session.Store` | `UpdateTitle(ctx, sessionID, expectedTitle, newTitle, at) error` | 基于 `WHERE id=? AND title=?` 条件改名，并发过期返回 `request.conflict` |
| `session.Store` | `SetApprovalMode(ctx, sessionID, mode, at) (core.Session, error)` | 持久化单会话审批模式覆盖或清除覆盖回归继承全局 |
| `session.Store` | `Delete(ctx, sessionID) error` | 先删除 SQLite 会话元数据，再删除 `sessions/<sessionID>/` 历史目录 |
| `session.Store` | `MainLogPath(sessionID) string` | 返回主代理 JSONL 历史文件绝对路径 |
| `session.Store` | `IsEmptySession(sessionID) (bool, error)` | 按主日志文件大小判定是否为空会话（供退出清理空会话使用） |
| `session.Store` | `OpenSession(ctx, sessionID, mainAgentID) (*LoadedSession, error)` | 冷加载会话：主代理执行物理 `RecoverTail` 并加载首屏分页，历史子代理执行单次打开首尾轻量探针（半行时先物理 `RecoverTail`），未以 `run_summary` 闭合时仅扫出 `UnfinishedRun`（散落片段与前序累计）交由业务层计算补齐，返回 `LoadedSession`（不常驻缓存模型上下文） |
| `session.SessionLog` | `Append(ctx, agentID, header, entry) (int64, error)` | 单写者追加单条 JSONL 记录（首写自动落 `HistoryHeader`），返回物理 `offset` |
| `session.SessionLog` | `AppendAndSync(ctx, agentID, header, entry) (int64, error)` | 追加并强制刷盘（用于终态 `run_summary`），返回物理 `offset` |
| `session.SessionLog` | `AppendBatchAndSync(ctx, agentID, entries) ([]int64, error)` | 原子批量追加并刷盘至已有非空 Agent 日志（常驻句柄复用，未常驻历史子代理临时打开写完即关，保持常驻句柄数不变） |
| `session.SessionLog` | `ReadContextHistory(ctx, agentID) ([]core.HistoryEntry, error)` | 从文件尾倒扫至最近 `summary` 并按 `retainedOffsets` 补齐保留项，直建模型上下文历史 |
| `session.SessionLog` | `ReadBackward(ctx, agentID, before *int64, limit int) (HistoryPage, error)` | 校验物理游标 `before` 后倒序分页读取，跨页边界自动保持工具声明与回执成对 |
| `session.SessionLog` | `CreateAgentLogFile(ctx, agentID) error` | 为新派发的子代理创建 0 字节日志文件并打开常驻句柄；已存在返回 `request.conflict` |
| `session.SessionLog` | `OpenAgentLogFile(ctx, agentID) error` | 按需为已存在的历史 Agent 日志打开常驻句柄（已打开幂等返回 `nil`，缺失返回 `generic.not_found`） |
| `session.SessionLog` | `HasAgentLogFile(agentID) bool` | 检查指定 Agent 的日志文件是否已常驻于当前会话内存表 |
| `session.SessionLog` | `Close(ctx) error` | 刷盘并关闭该会话下全部已打开的 Agent 句柄 |
| `jsonl` | `Create(ctx, path) error` | 以不覆盖方式创建 0 字节空日志文件 |
| `jsonl` | `Open(ctx, path) (*File, error)` | 校验普通文件后打开已存在的 JSONL 文件并返回独占读写句柄 |
| `jsonl` | `CheckRegularFile(path) error` | 通过 `Lstat` 校验路径为普通文件，拒绝符号链接与目录 |
| `jsonl` | `RecoverTail(ctx, path, backupDir) error` | 执行 O(1) 物理半行检查与备份截断（`incomplete-tail-*`） |
| `jsonl` | `ReadFirstLine(ctx, path) (Record, bool, error)` | 单次只读打开读取首行后立即关闭句柄 |
| `jsonl` | `ReadLastLine(ctx, path) (Record, bool, error)` | 单次只读打开以 O(1) 读取末行后立即关闭句柄 |
| `jsonl` | `ReadFirstAndLastLine(ctx, path) (Record, Record, bool, error)` | 单次只读打开读取首行与末行后立即关闭句柄（单行文件免二次读取） |
| `jsonl` | `ReadBackward(ctx, path, minOffset, before, limit) ([]Record, *int64, error)` | 单次只读打开以 64 KiB 块缓冲反向读取分页后立即关闭句柄 |
| `jsonl` | `ScanBackward(ctx, path, minOffset, before, visit) error` | 单次只读打开以 64 KiB 块缓冲向左连续切分完整行并回调 `visit`，完成后立即关闭句柄 |
| `jsonl.File` | `Append(ctx, line) (Record, error)` | 在文件锁内追加写入单条完整字节行（不强制刷盘） |
| `jsonl.File` | `AppendAndSync(ctx, line) (Record, error)` | 在文件锁内追加写入单条完整字节行并同步刷盘 |
| `jsonl.File` | `AppendBatch(ctx, lines, sync) ([]Record, error)` | 在文件锁内将多条完整字节行合并为一次原子写入（可选同步刷盘，失败整体回滚） |
| `jsonl.File` | `ReadFirstLine(ctx) (Record, bool, error)` | 在文件锁内读取首行 |
| `jsonl.File` | `ReadLastLine(ctx) (Record, bool, error)` | 在文件锁内以 O(1) 读取末行 |
| `jsonl.File` | `ReadAtOffset(ctx, offset) (Record, error)` | 在文件锁内校验行边界并读取从 `offset` 开始的单条完整记录（调用方保证 `offset` 范围有效） |
| `jsonl.File` | `ReadBackward(ctx, minOffset, before, limit) ([]Record, *int64, error)` | 在文件锁内以 64 KiB 块缓冲反向读取最多 `limit` 条记录 |
| `jsonl.File` | `ScanBackward(ctx, minOffset, before, visit) error` | 在文件锁内以 64 KiB 块缓冲向左连续切分完整行并回调 `visit` |
| `jsonl.File` | `RecoverTail(ctx, backupDir) error` | 在已打开文件句柄上执行 O(1) 物理尾部半行备份截断并更新文件长度 |
| `jsonl.File` | `Close(ctx) error` | 同步刷盘并幂等关闭底层文件句柄 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`Project`、`InvalidProject`、`ProjectList`、`Session`、`HistoryHeader`、`HistoryEntry`、`AgentTotals`、`Error`、`Failure`）、`backend/internal/platform`（路径规范化与符号链接检查）、`modernc.org/sqlite`（仅 `storage/session` 引入）。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-validation`。

## 4. 核心数据结构与状态不变量

- **物理布局唯一真相源**：
  - `projects/<projectID>/project.json`：项目身份、名称、规范化路径与状态，要求文件内 `ID == 目录名`。
  - `sessions.db`：`sessions` 单表（`id, project_id, title, state, approval_mode, created_at, updated_at`），不存用量统计；仅在 `session.Initialize` 首启缺失时创建与建表，`session.Open` 严格以 `mode=rw` 只打开已有库并做只读表结构校验，绝不改写损坏或非本系统数据库文件。
  - `sessions/<sessionID>/agents/<agentID>.jsonl`：新建为空 0 字节文件；首次写入业务事实前自动在 `offset=0` 写入 `HistoryHeader` 并缓存 `headerEnd`。
- **严格格式门禁**：`storage/project` 与 `storage/session/codec.go` 对磁盘持久化文件统一采用 `DisallowUnknownFields()` 且拒绝尾随非空白字节；复用 `core` 结构体 JSON tag（不复制磁盘 DTO），严格校验 `HistoryHeader.Version == 1` 与记录结构不变量。
- **按需懒打开不变量**：`OpenSession` 仅为主代理建立常驻 `*jsonl.File` 句柄；历史子代理探针通过 `ReadFirstAndLastLine` 单次只读打开读取首尾行后立即关闭句柄（存在物理半行先执行 `RecoverTail`，末行非 `run_summary` 时只读倒扫出 `UnfinishedRun` 后立即关闭，业务层通过 `AppendBatchAndSync` 临时打开写盘并立即关闭），直到用户点开详情分页或新调度子代理时才按需打开常驻句柄。
- **物理与业务恢复职责边界**：存储层仅负责字节行级物理半行修复（`RecoverTail`）与未以 `run_summary` 闭合区间的逆向扫描，通过 `UnfinishedRun { PrevTotal, Entries }` 将散落记录（按旧到新）原样交予业务层，不在存储层内编码 Run 统计口径或工具协议闭合规则。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 初始化与打开：上层启动装配先就绪数据目录并调用 `session.Initialize` 完成首启缺失或空文件建库/建表（已有非空库不改动），再调用 `session.Open` 以 `mode=rw` 打开已有库、应用连接级 PRAGMA 并只读核验 `sessions` 目标列；若 `Open` 返回 `storage.corrupted`，由上层记日志并调用 `session.Rebuild` 原子重建新库后重新打开。
  - 创建会话：`MkdirAll` 创建 `sessions/<sessionID>/agents/` -> 创建 0 字节主日志文件 -> SQLite 事务插入元数据；SQLite 失败则清理日志目录。
  - 冷加载：`MainAgent` 执行物理 `RecoverTail` -> 读首行解析 `HistoryHeader` -> `ReadBackward` 取得首屏（若末行非 `run_summary`，沿 `NextCursor` 继续扫出 `MainUnfinished`）；扫描目录发现其他 `<agentID>.jsonl`，经 `ReadFirstAndLastLine`（必要时先物理 `RecoverTail`）汇总 `Subagents`（若末行非 `run_summary`，只读倒扫出 `AgentProbe.Unfinished`）。
  - 分页读取：`ReadBackward` 校验 `before` 位于 `[headerEnd, fileSize]` 且前一字节为 `\n`，收集满 `limit` 条后若最早一条为 `role=="tool"` 且 `start > headerEnd` 则额外向前多读 1 条，避免工具声明与回执跨页拆散。
- **并发与锁边界**：
  - `storage/project.Store` 无应用层锁，靠同目录临时文件 `Write + Sync + Rename` 保证读端只见完整快照；
  - `storage/session.Store` SQLite 仓储无额外应用层锁，改名通过原子条件 `WHERE id=? AND title=?` 识别并发冲突；
  - `SessionLog` 持有 `agents map[string]*agentLog` 读写锁保护索引，每个 `agentLog` 与底层 `jsonl.File` 各自独立互斥锁串行化单文件追加、刷盘、读取与关闭（锁外不跨 Agent 阻塞）；
  - 删除会话前由上层会话所有者先保证停运并关闭 `SessionLog`，本层先删 SQLite 元数据使会话立即不可见，再 `RemoveAll(sessions/<sessionID>)`。
- **失败与取消策略**：
  - `session.Initialize` / `session.Rebuild` 通过临时文件建库建表、关闭连接后原子重命名，失败自动清理临时库及 `-wal`/`-shm` 残留，绝不遗留半成品空库；
  - 写入失败先 `Truncate` 回滚至写前偏移；若连截断都失败则熔断该 `jsonl.File`（后续读写直接拒绝）并 `errors.Join` 保留主/次双错；
  - 五类清晰错误分类（严格遵循 `contract-error-protocol`）：`generic.not_found`（库文件或记录缺失）、`request.conflict`（重复创建或改名冲突）、`generic.invalid_value`（外部分页游标越界或非行边界）、`storage.incompatible_version` / `storage.corrupted`（版本不兼容、损坏 SQLite/缺表、损坏行或非行边界 `retainedOffsets`，**严格保留原文件不动**）、`execution.storage_error`（底层读写/刷盘错误）。

## 6. 代码落点

- 根路径：`backend/internal/storage/`（下设独立子包 `project/`、`session/`、`jsonl/`；具体文件清单统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（按独立存储边界分包、取消 `Store` 总管壳）**：`storage/project`（纯文件、无关闭生命周期、零 SQLite 依赖）与 `storage/session`（SQLite + JSONL、有 `Close`）各自独立构造并注入上层，避免无意义的聚合透传壳；存储逻辑统一收口在 `storage/` 下，不散落进 `sdk` 或业务核心域。
- **取舍 2（将 `sessions.db` 初始化、重建与 `Open` 解耦）**：`Initialize` 负责缺失或空文件原子建库，`Rebuild` 负责异常库直接原子重建，`Open` 严格以 `mode=rw` 只打开已有库并只读校验目标列；既保证 `Open` 职责纯粹，又能让上层在异常库场景下记日志后自动重建恢复启动。
- **取舍 3（物理恢复归存储、业务统计与闭合补齐归业务层）**：存储层仅负责字节行级 `RecoverTail`、未闭合片段扫描与原子批量刷盘（`AppendBatchAndSync`），不写死 Run 轮次/请求数/工具步数统计口径与工具回执闭合规则，避免业务统计口径在存储层与执行层双处漂移；代价是业务层冷加载时需对罕见非空 `UnfinishedRun` 显式调用一次计算与补写。
- **取舍 4（历史子代理冷开首尾探针而非全量开句柄）**：单会话长期积累大量历史子代理时，单次打开读首尾行的探针可将冷开常驻句柄固定为 1（仅主代理）且每文件仅开关一次；代价是点开旧子代理首次翻页时有一次轻量按需打开开销。
