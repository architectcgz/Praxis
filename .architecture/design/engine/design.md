---
id: design-engine
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03, REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-history-jsonl, contract-events, contract-error-protocol, design-core, design-storage, design-memory, design-skill, design-toolcore, design-modelcall, design-context, design-approval, design-toolexec]
read_when: 修改 Engine 房间注册、单协程 Room 邮箱任务调度、群聊 FloorController 轮流发言、RunLoop、隔离定时 JobRunner 或同步 ask_agent 时读取。
---

# 多房间与多 Agent 运行引擎（`engine`）设计

## 1. 职责与非职责

- **负责**：
  - `Engine`：持有全进程只读/原子快照共享依赖并按需懒加载管理活跃房间表 `map[string]*Room`（`c2c-main` 常驻预热，群房间支持空闲驱逐释放句柄）。
  - `Room`：每个活跃房间独占 **1 个单协程 Actor**，通过串行邮箱 `inbox chan roomTask` 顺序处理一切状态变更（`UserTurn`、`HeartbeatTick`、`CompactSegment`、`ResetSegment`、`ChangeWorkDir`、`ChangeApprovalMode`、`DeliverJobSummary`、`CloseRoom`），独占该房间的 `workDir`、`approvalMode`、活跃 `segment`、单打开 `*transcript.Log` 与 `Budget`；同时提供非阻塞控制面（`CancelActive`、`Status`）。
  - `FloorController`：管理群聊多 Agent 房间发言权选择、内部总线接力（`handoff` / `freeform`）、拟人停顿节奏（`replyPaceMs` 默认 `900ms` 可取消）、`[PASS]` 静默退出、最大接力跳数上限、禁止同 Agent 连续自接力及主人插话立即抢占。
  - `RunLoop`：无状态单 Agent ReAct 多轮循环，按 `AgentSpec` 与当前 `RuntimeSnapshot` 冻结本轮工具集、技能视图与记忆视图，发射带 `AgentID` 的 6 变体 `core.StreamEvent`，即时追加 `msg`/`trace`/`run_end`。
  - `JobRunner`：在 `c2c-main` 邮箱之外独立协程运行隔离定时任务，写入 `transcripts/jobs/<scheduleId>/<ts>_<runId>.jsonl` 并在 `defer` 立刻关闭句柄，遵循 `readonly | allowlist | bypass` 无人值守策略，完成后向目标房间投递轻量 `DeliverJobSummary`。
  - `AskAgent`：提供可选轻量同步只读咨询能力，在独立内存上下文运行只读 `RunLoop` 并将精简结果与 `trace(event="subrun")` 回流主运行，与父运行同生共死。
- **不负责**：
  - 不解析 QQ 网关帧、防抖聚合、跨机器人去重或斜杠语法（归属 `design-channel` 与 `design-daemon`）。
  - 不负责定时触发计时与免打扰日计数判定（归属 `design-proactive`）。

## 2. 对外接口

### 构造与装配依赖

- `NewEngine(deps Dependencies) *Engine`
  - 注入依赖（`Dependencies`）：`Config *config.Holder`、`DB *sqlite.Database`、`Transcripts *transcript.Store`、`Tools *toolcore.Registry`、`Model ModelCaller`、`Approval *approval.Gate`、`Executor *toolexec.Executor`（独占工具输出溢盘器）、`Compressor *context.Compressor`（已绑定预压缩记忆刷盘回调）、`PromptBuilder AgentPromptBuilder`；群聊空闲回收阈值固定为 `15min`。
- `NewAskAgentTool() (toolcore.Tool, func(*Engine))`
  - 构造同步只读协作工具 `ask_agent` 及其引擎绑定函数：工具先注册进工具注册表，`NewEngine` 返回后且任何房间运行前调用绑定函数一次。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Engine` | `SubmitUserTurn(ctx context.Context, roomID string, turn UserTurn) error` | 确保房间已打开并向其串行邮箱投递用户发言任务；若为群房间同时立刻抢占清空剩余排队接力 |
| `Engine` | `CreateGroupRoom(ctx context.Context, alias string) (core.RoomMeta, error)` | 以全部已配置智能体为成员、全局工作目录为初始目录创建新群聊房间 |
| `Engine` | `SubmitHeartbeat(ctx context.Context, tick HeartbeatTick) (sent bool, text string, err error)` | 向 `c2c-main` 投递主动关怀检查；房间忙碌则立刻静默跳过，返回 `[NO_REPLY]` 不写轨迹，发送时原子批次落盘 |
| `Engine` | `CompactRoom(ctx context.Context, roomID, focus string) (CompactStats, error)` | 向房间投递 `CompactSegment` 手动压缩任务并返回压缩前后估算 Token |
| `Engine` | `ResetRoomSegment(ctx context.Context, roomID string) (int, error)` | 向房间投递 `ResetSegment`（`/new`），先执行预压缩记忆提炼，关闭旧段 FD 并开启下一段 |
| `Engine` | `UpdateRoomWorkDir(ctx context.Context, roomID, dir string) error` | 向房间投递 `ChangeWorkDir`（`/cd`），与运行态严格串行并持久化至 `rooms` 表 |
| `Engine` | `UpdateRoomApprovalMode(ctx context.Context, roomID string, mode core.ApprovalMode) error` | 向房间投递 `ChangeApprovalMode`（`/mode`），立即对下一次操作生效并持久化 |
| `Engine` | `UpdateRoomModel(ctx context.Context, roomID, modelRef, reasoning string) error` | 持久化更新房间运行期活跃模型覆写，不干扰当前在途回合 |
| `Engine` | `CancelRoom(roomID string) bool` | 非阻塞控制面：立即取消活跃 Run `ctx`、清空群聊排队接力并撤销房间全部待审批 |
| `Engine` | `RoomStatus(roomID string) RoomStatus` | 非阻塞读取房间实时状态（`Idle` / `Running` / `WaitingApproval` / `Compacting`）、模型、目录与累计统计 |
| `Engine` | `RunJob(ctx context.Context, schedule core.Schedule, deliver JobDeliverFunc) error` | 独立协程隔离执行定时任务，落盘独立轨迹、调用 `deliver` 外部推送并向目标房间投递 `DeliverJobSummary` |
| `ask_agent` 工具 | `Execute(ctx context.Context, env toolcore.Environment, args askAgentArgs) (toolcore.ToolResult, error)` | 同步内存只读专项咨询（限定只读工具、禁递归、禁审批、随父 `ctx` 同生共死） |
| `Engine` | `Shutdown(ctx context.Context) error` | 取消所有房间与定时任务，串行排空 `CloseRoom` 关闭全部打开的 JSONL 文件句柄 |

## 3. 依赖契约

- 消费的下层端口：`core`、`platform`、`storage/{transcript,sqlite}`、`memory`、`skill`、`toolcore`、`modelcall`、`context`、`approval`、`toolexec`。
- 遵守的共享契约：`contract-history-jsonl`、`contract-events`（发射 6 变体 `core.StreamEvent`）、`contract-error-protocol`、`contract-validation`（B5 群路由响应核验）。

## 4. 核心数据结构与状态不变量

- **`roomTask` 联合任务类型（零 CQRS 命名）**：
  - `UserTurn`（用户私聊或群聊输入：`Text`、`MentionedAgents`、`OnEvent`）
  - `HeartbeatTick`（私聊主动关怀检查）
  - `CompactSegment`（手动 `/compact`）
  - `ResetSegment`（`/new` 切段）
  - `ChangeWorkDir`（`/cd`）
  - `ChangeApprovalMode`（`/mode`）
  - `DeliverJobSummary`（定时任务单行交接写入）
  - `CloseRoom`（空闲驱逐或关机收尾）
- **三模式统一运行不变量**：
  - **私聊 C2C（`kind = c2c`）**：固定 `c2c-main`，`ScopedView = memory.ViewForC2C`，单成员 `primary`，`HeartbeatTick` 与 `UserTurn` 共享串行邮箱彻底消除竞态与 3 次写交错；
  - **群聊多 Agent（`kind = group`）**：共享单段轨迹，`ScopedView = memory.ViewForGroup`（彻底阻断私聊隐私），按 `FloorController` 驱动轮流发言与内部总线接力，每位成员各自计算 `BuildForAgent` 视角与 `(roomID, agentID)` 缓存键；
  - **隔离定时任务（`kind = job`）**：在房间邮箱外独立运行，文件句柄 `defer Close()`，不阻塞聊天也不向主对话塞入中间工具细节。
- **群聊防循环与主人至上不变量（`FloorController`）**：
  - 每次人类输入后硬上限 `maxAgentHops`（默认 4，最大 8），禁止同 Agent 连续自我接力（`maxConsecutiveSameAgent = 1`），去重重复点名，单 Agent 回合超时 `3m`（安全落在 QQ 5 分钟被动窗口内）；
  - 相邻 Agent 发言间插入可被取消的 `replyPaceMs`（默认 `900ms`）自然节奏停顿；单机器人模式下根据剩余被动配额（`5 - used_seq`）预留收口槽位；
  - 主人任意新消息到达或 `/stop` 立刻通过原子版本号/取消函数清空剩余未执行接力队列。
- **预压缩记忆提炼不变量（`BeforeCompact`）**：通过 `Engine` 注入 `Compressor`，严格绑定当前房间的 `ScopedView`（群聊绝不能写 `profile.md`），限定 1 回合 + 仅记忆工具 + 30 秒超时 + 失败非致命。

## 5. 关键流程与并发/异常边界

- **冷开恢复流程**：首次访问某房间时，`Engine` 从 `sqlite.DB` 读取 `RoomMeta` -> `transcript.OpenSegment` 修复半行并扫描 -> 若尾段有未闭合 `assistant(tool_call)` 或缺 `run_end`，由 `Room` 启动前经 `AppendBatchAndSync` 原子闭合中断态 -> 启动该房间单协程循环。
- **并发与锁边界**：
  - `Engine` 短互斥锁仅保护 `rooms` 映射增删；
  - `Room` 内部全部可变状态与 `*transcript.Log` 写路径由单协程独占无锁；控制面 `activeCancel`、`pendingHopsCancel` 与 `status` 快照由极短原子/互斥区保护，绝不在持锁期做任何 I/O 或阻塞等待；
  - 每次 `RunLoop` 启动一次性抓取 `RuntimeSnapshot` 并冻结 `ToolSet` 与 `AgentSkills`，运行中热重载或 MCP 断线重连不扰动在途回合。
- **失败与取消边界**：`RunLoop` 在任何错误或 `/stop` 退出路径均同步落盘 `run_end`（若 `AppendAndSync` 失败则带 `ErrStorage` 发射 `EventRunFinished` 明确提示未确认落盘）并保证闭合流式状态；`AskAgent` 严格继承父 `ctx` 取消，杜绝孤儿运行。

## 6. 代码落点

- 根路径：`backend/internal/engine/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（单协程 `Room` 邮箱 Actor 统一承载聊天、关怀、压缩、切目录与切段）**：以单线程所有权保证 `/cd`、主动关怀批次写入、压缩与房间关闭天然有序无竞态，同时实现私聊与多群聊之间并发隔离。
- **取舍 2（多 Agent 交互完全在内部 `Room` 总线流转，不依赖平台机器人互 `@` 回声）**：QQ 官方接口不向机器人投递其他机器人的消息，内部总线既绕开平台硬限制又让 `FloorController` 可以毫秒级执行主人插话抢占与防循环保护。
- **取舍 3（轻量同步只读 `AskAgent` 处理私聊专项咨询）**：复杂多角色协作由群聊房间承担，私聊偶发只读调研在独立内存上下文同步执行并随父上下文取消，零额外持久化文件句柄与后台孤儿状态。
