---
id: design-storage
layer: module
access: read-only
covers: [REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-PROACT-01, REQ-PROACT-02, REQ-CHAN-01]
depends: [contract-history-jsonl, contract-error-protocol, contract-validation, design-core, design-platform]
read_when: 修改 v:2 可分析 JSONL 轨迹读写与恢复，或修改 praxis.db SQLite 顺序迁移、房间/绑定/定时/状态仓储时读取。
---

# 持久化存储（`storage`）设计

## 1. 职责与非职责

- **负责**：
  - `storage/transcript`：提供遵循 `contract-history-jsonl` 的 `v:2` 追加式可分析 JSONL 轨迹引擎，负责按 `(c2c | room | job)` 打开段文件、O(1) 尾行完整性检查与半行备份截断、单趟前扫恢复活跃窗口与累计统计、带截断回滚的单条/批次追加写与严格单 FD 生命周期管理。
  - `storage/sqlite`：管理 `~/.praxis/praxis.db`（`modernc.org/sqlite` 纯 Go 无 CGO + WAL 模式 + 嵌入式 `schema_migrations` 顺序迁移），提供 `rooms`、`room_bindings`、`schedules` 与 `kv_state` 四张运行态元数据表仓储。
- **不负责**：
  - 不在 SQLite 中存储对话正文、工具输出或记忆索引（记忆归属 `design-memory`）。
  - 不承担上下文视角投影、压缩摘要策略或定时任务执行编排（分别归属 `design-context`、`design-engine`、`design-proactive`）。

## 2. 对外接口

### 构造与装配依赖

- `sqlite.Open(dbPath string) (*DB, error)`：打开或创建 `praxis.db`，启用 WAL 与外键约束，顺序执行嵌入式 `schema_migrations`。
- `transcript.NewStore(transcriptsDir, corruptDir string) *Store`：注入轨迹根目录与损坏尾行备份目录。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `transcript.Store` | `OpenSegment(ctx, kind RoomKind, roomID string, segment int, workDir string) (*Log, RecoveryState, error)` | 打开或新建房间段文件，执行 O(1) 尾行修复与单趟前扫，返回单 FD 句柄与恢复快照 |
| `transcript.Store` | `OpenJobLog(scheduleID, scheduleName, runID string) (*Log, error)` | 为单次隔离定时任务创建独立追踪文件（调用方必须 `defer Close()`） |
| `transcript.Log` | `Append(rec core.TranscriptRecord) (int64, error)` | 分配单调 `seq` 并以 `SetEscapeHTML(false)` 写入单行 JSON，失败自动 `Truncate` 回滚 |
| `transcript.Log` | `AppendAndSync(rec core.TranscriptRecord) (int64, error)` | 写入单条记录并执行 `fsync`（用于用户输入、`compact`、`run_end`） |
| `transcript.Log` | `AppendBatchAndSync(recs []core.TranscriptRecord) (int64, error)` | 在单次缓冲写与单次 `fsync` 内原子提交多条记录（主动关怀、定时交接、崩溃闭合） |
| `transcript.Log` | `ActiveWindow() (CompactCheckpoint, []core.TranscriptRecord)` | 返回最近一次 `compact`（含 `retainedSeqs`）及之后的活跃 `msg` 切片（已跳过 `trace`/`run_end`） |
| `transcript.Log` | `Stats() SegmentStats` | 返回当前段累计运行数、轮次、工具步数与全量 `TokenUsage` |
| `transcript.Log` | `Close() error` | 刷盘并关闭唯一文件句柄，防止 FD 泄漏 |
| `sqlite.DB` | `UpsertRoom(ctx, meta core.RoomMeta) error` | 创建或更新房间元数据（含 `work_dir`、`approval_mode`、`active_segment`、`active_model`、`updated_at`） |
| `sqlite.DB` | `GetRoom(ctx, idOrAlias string) (core.RoomMeta, error)` | 按 ID 或唯一别名查询房间元数据 |
| `sqlite.DB` | `BindRoomChannel(ctx, binding RoomBinding) error` | 写入或更新 `(channel_type, bot_id, external_chat_id) -> (room_id, owner_member_id)` 跨机器人群映射 |
| `sqlite.DB` | `ResolveRoomBinding(ctx, channelType, botID, externalChatID string) (RoomBinding, bool, error)` | 按渠道与机器人视角群标识反查唯一逻辑 `room_id` 与群内主人标识 |
| `sqlite.DB` | `ListRoomBindings(ctx, roomID string) ([]RoomBinding, error)` | 列出逻辑房间已绑定的全部机器人通道映射 |
| `sqlite.DB` | `CreateSchedule(ctx, item Schedule) error` | 插入定时任务（受 `WHERE enabled = 1` 部分唯一索引保护，已完成 `once` 名称可复用） |
| `sqlite.DB` | `ListSchedules(ctx, includeDisabled bool) ([]Schedule, error)` | 列出持久化定时任务供 `/schedules` 与调度器加载 |
| `sqlite.DB` | `AdvanceSchedule(ctx, id string, nextRunAt *time.Time, enabled bool, lastStatus string) error` | 原子推进周期任务下次触发时间或停用已完成/过期 `once` 任务 |
| `sqlite.DB` | `DeleteSchedule(ctx, nameOrID string) error` | 删除或停用指定定时任务 |
| `sqlite.DB` | `GetKV(ctx, key string) (string, bool, error)` | 读取 `kv_state` 键值（主人绑定、心跳日计数、双冷却时间戳） |
| `sqlite.DB` | `SetKV(ctx, key, value string) error` | 原子写入 `kv_state` 键值 |
| `sqlite.DB` | `RecordHeartbeatAtomic(ctx, day string, now time.Time, maxPerDay int) (allowed bool, count int, err error)` | 在单事务内原子核对日上限并更新 `heartbeat_day`、`heartbeat_count` 与 `last_heartbeat_at` |
| `sqlite.DB` | `Close() error` | 执行 WAL checkpoint 并关闭 SQLite 连接 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`modernc.org/sqlite`。
- 遵守的共享契约：`contract-history-jsonl`、`contract-error-protocol`、`contract-validation`（B3 持久化反序列化边界）。

## 4. 核心数据结构与状态不变量

- **SQLite 5 表结构（`praxis.db`）**：
  - `schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`；
  - `rooms(id TEXT PRIMARY KEY, alias TEXT UNIQUE, kind TEXT NOT NULL, work_dir TEXT, approval_mode TEXT, active_segment INTEGER NOT NULL, active_model TEXT, members_json TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`；
  - `room_bindings(channel_type TEXT NOT NULL, bot_id TEXT NOT NULL, external_chat_id TEXT NOT NULL, room_id TEXT NOT NULL, owner_member_id TEXT NOT NULL, bound_at TEXT NOT NULL, PRIMARY KEY (channel_type, bot_id, external_chat_id))`；
  - `schedules(id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, cron_expr TEXT, run_at TEXT, timezone TEXT NOT NULL, prompt TEXT NOT NULL, agent_id TEXT NOT NULL, target_room_id TEXT NOT NULL, approval_policy TEXT NOT NULL, enabled INTEGER NOT NULL, next_run_at TEXT, last_run_at TEXT, last_status TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)` + 部分唯一索引 `CREATE UNIQUE INDEX idx_schedules_active_name ON schedules(name) WHERE enabled = 1`；
  - `kv_state(key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`。
- **单 FD 与无写锁不变量**：每个活跃 `Room` 独占 1 个 `*transcript.Log`，由单协程串行追加，绝不并发共享写句柄；`/new` 先 `Close()` 旧段句柄再打开新段。
- **压缩检查点逻辑寻址不变量**：`ActiveWindow` 完全依据 `compact.compactedThroughSeq` 与 `compact.retainedSeqs` 在内存切片中重建，无任何字节偏移读写。

## 5. 关键流程与并发/异常边界

- **正常流程**：打开段 -> `RecoverTail` 检查末字节并按需备份截断至 `logs/corrupt/` -> 单趟前扫构建 `nextSeq` 与 `ActiveWindow` -> 若发现未闭合运行由 `engine` 经 `AppendBatchAndSync` 补写中断记录 -> 运行期单协程顺序追加。
- **并发与锁边界**：`transcript.Log` 严格单协程所有权，零互斥锁；`sqlite.DB` 使用 WAL 模式与 `busy_timeout`，事务短小无外网/模型调用。
- **失败与取消边界**：`Write`/`Sync` 失败立即 `Truncate(startOffset)` 回滚并保留主错；完整行 JSON 损坏或 `v != 2` 立刻返回 `ErrStorage(corrupted | incompatible_version)` 且保持原文件完好不动；迁移失败整体回滚事务停止启动。

## 6. 代码落点

- 根路径：`backend/internal/storage/`（含 `transcript/` 与 `sqlite/`，具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（单趟逻辑 `seq` 顺序前扫恢复）**：单对话段经 `/new` 与自动压缩后体量天然有界（通常数 MB 内），单趟线性前扫在毫秒级完成，避免复杂的物理字节偏移与反向块切分逻辑。
- **取舍 2（嵌入式 `schema_migrations` 顺序迁移表）**：数据库结构演进只需新增递增编号 SQL 迁移脚本即可平滑升级个人数据，无需人工重建 `praxis.db`。
- **取舍 3（定时任务部分唯一索引 `WHERE enabled = 1`）**：一次性提醒完成后 `enabled = 0`，用户可自然复用“每日提醒”“买菜”等常见任务名而无需人工清理历史记录。
