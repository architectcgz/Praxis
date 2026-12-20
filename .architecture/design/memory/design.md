---
id: design-memory
layer: module
access: read-only
covers: [REQ-MEM-01, REQ-MEM-02]
depends: [contract-error-protocol, contract-validation, design-platform]
read_when: 修改长期记忆目录结构、ScopedView 隐私强隔离、原子 Markdown 局部修补、预算警告或纯 Go CJK 检索时读取。
---

# 作用域长期记忆（`memory`）设计

## 1. 职责与非职责

- **负责**：
  - 独占管理 `~/.praxis/memory/` 下的四类人类可读 Markdown 记忆文件：`profile.md`（主人私密档案）、`notes/<slug>.md`（主人私密专题笔记）、`rooms/<roomId>.md`（群房间共享记忆）与 `agents/<agentId>.md`（单 Agent 非私密工作笔记）。
  - 提供结构性权限句柄 `ScopedView`：不同运行场景（私聊 C2C、群聊房间、隔离定时任务）只拿到受限视图，绝不暴露原始 `*Store`，从类型与调用链源头杜绝群聊读写主人私密 `profile.md` 或 `notes/*.md`。
  - 提供原子读写（临时文件 + `fsync` + 原子重命名）、`append`/`overwrite`/`patch`（按 `old_text`/`new_text` 唯一匹配修补）与 `Delete` 清理能力。
  - 提供零 SQLite 依赖的纯 Go CJK 二元组 + ASCII 词频/BM25 混合检索器，覆盖 1 字、2 字及多字中文与英文查询，即时反映用户手工修改。
  - 监控核心档案体积预算（默认 `8 KiB`），超 80% 自动生成 `[Memory Budget Warning]` 提示模型精简整理。
- **不负责**：
  - 不依赖 `storage/sqlite` 或外部向量数据库。
  - 不自行调用大模型（预压缩记忆提炼由 `context`/`engine` 经受限 `ScopedView` 驱动）。

## 2. 对外接口

### 构造与装配依赖

- `NewStore(memoryDir string, profileBudgetBytes int) *Store`
  - 注入 `~/.praxis/memory/` 根目录与档案字节预算（默认 8192）；零数据库或网络依赖。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Store` | `ViewForC2C(agentID string) *ScopedView` | 生成私聊伴侣视图：RW `profile.md` / `notes/*.md` / 自身 `agents/<id>.md`，RO `rooms/*.md` |
| `Store` | `ViewForGroup(roomID, agentID string) *ScopedView` | 生成群聊严格隔离视图：**彻底屏蔽 `profile.md` 与 `notes/*.md`**，仅 RW `rooms/<roomID>.md` 与自身 `agents/<agentID>.md` |
| `Store` | `ViewForJob(targetKind RoomKind, targetRoomID, agentID, writableNote string) *ScopedView` | 生成定时任务视图：按目标只读对应记忆，可选只写指定专题笔记，绝不静默改写 `profile.md` |
| `ScopedView` | `PromptSnapshot() (PromptMemory, error)` | 按作用域读取需注入动态系统提示词的档案/房间/工作笔记内容与超 80% 预算提醒 |
| `ScopedView` | `Read(target string) (string, error)` | 在允许作用域内读取指定目标（`profile`、`note:<slug>`、`room`、`agent`），越界返回 `ErrPermission` |
| `ScopedView` | `Write(req WriteRequest) error` | 支持 `append`/`overwrite`/`patch` 原子写入允许目标，`patch` 要求 `old_text` 精确唯一命中 |
| `ScopedView` | `Delete(target string) error` | 在允许作用域内删除指定专题笔记（禁止删除 `profile.md`） |
| `ScopedView` | `Search(text string, limit int) ([]SearchHit, error)` | 仅扫描当前视图可读范围内的 `.md` 文件，使用纯 Go CJK 二元组 + ASCII BM25 返回排序命中片段 |
| `ScopedView` | `Summary() (ScopeSummary, error)` | 返回当前作用域各文件条目数与字节占用，供 `/memory` 斜杠指令展示 |

## 3. 依赖契约

- 消费的下层端口：`backend/internal/platform`（`NormalizePath`、`IsWithinRoot`、`LstatFile`、`IsLinkMode`、`SyncDir`、`IsWindowsReservedName`）、Go 标准库。
- 遵守的共享契约：`contract-error-protocol`（`ErrPermission`、`ErrInvalid`、`ErrNotFound`、`ErrStorage`）、`contract-validation`（B3 持久化名合法性与普通文件检查）。

## 4. 核心数据结构与状态不变量

- **四类物理文件与隔离矩阵**：

| 作用域 | `profile.md` | `notes/*.md` | `rooms/<roomId>.md` | `agents/<agentId>.md` |
| --- | --- | --- | --- | --- |
| C2C 私聊视图 | RW（预算 8 KiB） | RW | RO | RW（仅自身） |
| 群聊房间视图 | **禁止访问** | **禁止访问** | RW（仅本群，预算 8 KiB） | RW（仅自身，预算 4 KiB） |
| 定时任务视图 | 仅目标为 C2C 时 RO | 仅目标为 C2C 时 RO | 仅目标为本群时 RO | RO（可选指定单笔记 RW） |

- **文件原子性不变量**：全部写入通过同目录临时文件写满 -> `Sync` -> `Rename` 完成，任意中断不产生半截损坏 Markdown。
- **无索引漂移不变量**：检索直接读取作用域内 Markdown 原文并在内存中实时分词打分，个人记忆总量通常在数 MB 以内（毫秒级完成），手工编辑立刻生效且零同步状态。

## 5. 关键流程与并发/异常边界

- **纯 Go CJK 检索流程**：查询文本按字符类别拆分为 ASCII 词元（小写化）与 CJK 连续汉字的二元组（单字查询直接按单字匹配）-> 遍历作用域内允许文件按段落切分 -> 计算 BM25/词频得分与标题加权 -> 取前 `limit` 条返回 `{target, heading, snippet, score}`。
- **并发与锁边界**：`*Store` 内置按逻辑目标粒度的短读写锁（或单锁保护写入重命名，检索读快照不长时间持锁），跨房间并发读写安全。
- **失败与取消边界**：群聊视图访问 `profile` 或 `note:*` 一律直接拒绝返回 `ErrPermission`；`patch` 未命中或多处命中返回 `ErrInvalid` 提示调用方提供更精确上下文；拒绝符号链接目标。

## 6. 代码落点

- 根路径：`backend/internal/memory/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（纯 Go CJK 二元组内存检索，零数据库索引耦合）**：个人 Markdown 记忆总量通常在数 MB 以内，纯 Go 内存分词打分在毫秒级完成，既均匀支持 1 字、2 字及多字中文与英文查询，又即时反映手工编辑且免除影子索引同步复杂度。
- **取舍 2（以 `ScopedView` 结构性封装权限，而非在工具层靠 `if isGroup` 零散判断）**：Prompt 注入、`memory_*` 工具、预压缩记忆提炼与 `/memory` 指令共用同一视图对象，确保任何新增路径都不可能绕过私聊隐私隔离红线。
