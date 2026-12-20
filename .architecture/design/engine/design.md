---
id: design-engine
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03, REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-history-jsonl, contract-events, contract-error-protocol, design-core, design-storage, design-memory, design-skill, design-toolcore, design-modelcall, design-context, design-approval, design-toolexec]
read_when: 修改 Engine 房间注册、单协程 Room 邮箱任务调度、群聊被动旁听 ObserveGroupMessage、RunLoop、隔离定时 JobRunner 或同步 ask_agent 时读取。
---

# 多房间运行引擎（`engine`）设计

## 1. 职责与非职责

- **负责**：
  - `Engine`：持有全进程只读/原子快照共享依赖并按需懒加载管理活跃房间表 `map[string]*Room`（`c2c-main` 常驻预热，群房间空闲 15 分钟自动驱逐释放句柄）。每个进程内的全部房间均由本进程主 Agent（`primary`）独立发言。
  - `Room`：每个活跃房间独占 **1 个单协程 Actor**，通过串行邮箱 `inbox chan roomTask` 顺序处理一切状态变更（`UserTurn`、`ObserveGroupMessage`、`HeartbeatTick`、`CompactSegment`、`ResetSegment`、`ChangeWorkDir`、`ChangeApprovalMode`、`ChangeActiveModel`、`DeliverJobSummary`、`CloseRoom`），独占该房间的 `workDir`、`approvalMode`、活跃 `segment`、单打开 `*transcript.RoomLog` 与 `Budget`；同时提供非阻塞控制面（`CancelRoom`、`RoomStatus`、`Room`、`(*Room).Meta`）。
  - **群聊被动旁听（`ObserveGroupMessage`）**：将群内未点名本机器人或超过跳数上限的人类/同伴机器人消息以 `OriginGroupObserve` 同步落盘至对应群房间 JSONL 轨迹（保留 `Speaker` 与原文），**零模型调用**，让本 Agent 下次被点名时天然掌握完整群聊上下文。
  - `RunLoop`：无状态 ReAct 多轮循环，按当前 `config.Snapshot` 冻结本轮工具集、技能视图与记忆视图，发射 6 变体 `core.StreamEvent`，即时追加 `msg`/`trace`/`run_end`；群聊回合内置 `[PASS]` 流式抑制过滤器，模型决定静默退出时不向外吐出残片。
  - `JobRunner`：在 `c2c-main` 邮箱之外独立协程运行隔离定时任务，写入 `transcripts/jobs/<scheduleId>/<ts>_<runId>.jsonl` 并在 `defer` 立刻关闭句柄，遵循 `readonly | allowlist | bypass` 无人值守策略，完成后向目标房间投递轻量 `DeliverJobSummary`。
  - `AskAgent`：提供可选进程内轻量同步只读专项咨询能力（针对本地可选辅助 `agents/<id>/AGENT.md`），在独立内存上下文运行只读 `RunLoop` 并将精简结果与 `trace(event="subrun")` 回流主运行，与父运行同生共死。
- **不负责**：
  - 不解析 Telegram/QQ 协议帧、主人配对、`/bindgroup` 群绑定、群聊 `groupMaxBotHops` 跳数统计、防抖聚合或斜杠语法（归属 `design-channel` 与 `design-daemon`）。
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
| `Engine` | `EnsureC2CRoom(ctx context.Context) (core.RoomMeta, error)` | 确保默认私聊房间 `c2c-main` 已初始化并就绪 |
| `Engine` | `CreateGroupRoom(ctx context.Context, alias string) (core.RoomMeta, error)` | 以全局工作目录为初始目录创建新的逻辑群聊房间 |
| `Engine` | `ObserveGroupMessage(ctx context.Context, roomID string, msg ObservedMessage) error` | 向群房间串行邮箱投递被动旁听消息，以 `OriginGroupObserve` 同步落盘至 JSONL，不触发模型调用 |
| `Engine` | `SubmitUserTurn(ctx context.Context, roomID string, turn UserTurn) (TurnOutcome, error)` | 确保房间已打开并向其串行邮箱投递触发发言任务（携带 `Speaker`、`Text`、可选 `ExtraSystemHint` 与 `OnEvent`） |
| `Engine` | `SubmitHeartbeat(ctx context.Context, tick HeartbeatTick) (HeartbeatOutcome, error)` | 向 `c2c-main` 投递主动关怀检查；房间忙碌则立刻静默跳过，返回 `[NO_REPLY]` 不写轨迹，发送时原子批次落盘 |
| `Engine` | `CompactRoom(ctx context.Context, roomID, focus string) (CompactOutcome, error)` | 向房间投递 `CompactSegment` 手动压缩任务并返回压缩前后估算 Token |
| `Engine` | `ResetRoomSegment(ctx context.Context, roomID string) (int, error)` | 向房间投递 `ResetSegment`（`/new`），推进段号、关闭旧段 FD 并开启下一段（不执行预压缩记忆提炼；需提炼时由 `CompactRoom` 或自动压缩触发） |
| `Engine` | `ChangeRoomWorkDir(ctx context.Context, roomID, workDir string) error` | 向房间投递 `ChangeWorkDir`（`/cd`），与运行态严格串行并持久化至 `rooms` 表 |
| `Engine` | `ChangeRoomApprovalMode(ctx context.Context, roomID string, mode *core.ApprovalMode) error` | 向房间投递 `ChangeApprovalMode`（`/mode`），立即对下一次操作生效并持久化 |
| `Engine` | `ChangeRoomModel(ctx context.Context, roomID, modelRef string) error` | 持久化更新房间运行期活跃模型覆写，不干扰当前在途回合 |
| `Engine` | `CancelRoom(roomID string) bool` | 非阻塞控制面：立即取消活跃 Run `ctx` 并撤销房间全部待审批 |
| `Engine` | `ResolveApproval(decision approval.Decision) error` / `MarkApprovalDelivered(roomID, agentID, callID string) bool` | 衔接人工审批裁决与提示已送达顺序屏障 |
| `Engine` | `Room(roomID string) (*Room, bool)` | 非阻塞查询当前已加载活跃房间句柄（不触发冷开加载） |
| `Room` | `Meta() core.RoomMeta` | 线程安全读取房间元数据只读快照（`WorkDir`、`ApprovalMode`、`ActiveSegment`、`ActiveModel`） |
| `Engine` | `RoomStatus(roomID string) core.RoomStatus` | 非阻塞读取房间实时状态（`Idle` / `Running` / `WaitingApproval` / `Compacting`）与挂起审批 |
| `Engine` | `RunJob(ctx context.Context, schedule core.Schedule, deliver JobDeliverFunc) error` | 独立协程隔离执行定时任务，落盘独立轨迹、调用 `deliver` 外部推送并向目标房间投递 `DeliverJobSummary` |
| `ask_agent` 工具 | `Execute(ctx context.Context, env toolcore.Environment, args askAgentArgs) (toolcore.ToolResult, error)` | 同步内存只读专项咨询（面向本地辅助 `agents/<id>/AGENT.md`，限定只读工具、禁递归、禁审批、随父 `ctx` 同生共死） |
| `Engine` | `Shutdown(ctx context.Context) error` | 取消所有房间与定时任务，串行排空 `CloseRoom` 关闭全部打开的 JSONL 文件句柄 |

## 3. 依赖契约

- 消费的下层端口：`core`、`platform`、`storage/{transcript,sqlite}`、`memory`、`skill`、`toolcore`、`modelcall`、`context`、`approval`、`toolexec`。
- 遵守的共享契约：`contract-history-jsonl`、`contract-events`（发射 6 变体 `core.StreamEvent`）、`contract-error-protocol`、`contract-validation`。

## 4. 核心数据结构与状态不变量

- **`roomTask` 联合任务类型（零 CQRS 命名）**：
  - `UserTurn`（触发私聊或群聊回复：`Speaker`、`Text`、`ExtraSystemHint`、`OnEvent`）
  - `ObserveGroupMessage`（`ObservedMessage{Speaker, Text, At}`：被动旁听记录，零模型调用）
  - `HeartbeatTick`（私聊主动关怀检查）
  - `CompactSegment`（手动 `/compact`）
  - `ResetSegment`（`/new` 切段）
  - `ChangeWorkDir`（`/cd`）
  - `ChangeApprovalMode`（`/mode`）
  - `ChangeActiveModel`（`/model`）
  - `DeliverJobSummary`（定时任务单行交接写入）
  - `CloseRoom`（空闲驱逐或关机收尾）
- **三模式统一运行不变量**：
  - **私聊 C2C（`kind = c2c`）**：固定 `c2c-main`，`ScopedView = memory.ForC2C`，主 Agent `primary` 承接对话，`HeartbeatTick` 与 `UserTurn` 共享串行邮箱彻底消除竞态；
  - **群聊房间（`kind = group`）**：本进程主 Agent `primary` 独立运行，`ScopedView = memory.ForGroupRoom`（彻底阻断私聊隐私），被动旁听与触发发言经同一串行邮箱按真实时间顺序落盘，开启 `[PASS]` 静默过滤（无须补充时不发噪音）；
  - **隔离定时任务（`kind = job`）**：在房间邮箱外独立运行，文件句柄 `defer Close()`，不阻塞聊天也不向主对话塞入中间工具细节。
- **预压缩记忆提炼不变量（`BeforeCompact`）**：通过 `Engine` 注入 `Compressor`，严格绑定当前房间的 `ScopedView`（群聊绝不能写 `profile.md`），限定 1 回合 + 仅记忆工具 + 30 秒超时 + 失败非致命。

## 5. 关键流程与并发/异常边界

- **冷开恢复流程**：首次访问某房间时，`Engine` 从 `sqlite.Database` 读取 `RoomMeta` -> `transcript.OpenRoomLog` 修复半行并扫描 -> 若尾段有未闭合 `assistant(tool_call)` 或缺 `run_end`（忽略无 `runId` 的纯 `group_observe` 消息），由 `Room` 启动前经 `AppendBatchAndSync` 原子闭合中断态 -> 启动该房间单协程循环。
- **并发与锁边界**：
  - `Engine` 短互斥锁仅保护 `rooms` 映射增删；
  - `Room` 内部全部可变状态与 `*transcript.RoomLog` 写路径由单协程独占无锁；控制面 `activeCancel`、`meta` 快照与 `status` 快照由极短互斥区保护，绝不在持锁期做任何 I/O 或阻塞等待；
  - 每次 `RunLoop` 启动一次性抓取 `config.Snapshot` 并冻结 `ToolSet` 与 `AgentSkills`，运行中热重载或 MCP 断线重连不扰动在途回合。
- **失败与取消边界**：`RunLoop` 在任何错误或 `/stop` 退出路径均同步落盘 `run_end`（若 `AppendAndSync` 失败则带 `ErrStorage` 发射 `EventRunFinished` 明确提示未确认落盘）并保证闭合流式状态；`AskAgent` 严格继承父 `ctx` 取消，杜绝孤儿运行。

## 6. 代码落点

- 根路径：`backend/internal/engine/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（单协程 `Room` 邮箱 Actor 统一承载聊天、被动旁听、关怀、压缩、切目录与切段）**：以单线程所有权保证群聊旁听消息与触发发言严格保序、无锁写轨迹，同时实现私聊与多个绑定群之间并发隔离。
- **取舍 2（单房间固定归属本进程 `primary` Agent）**：跨 Agent 群协作由多个独立 Praxis 进程通过 Telegram 群原生完成，引擎保持极简，彻底避免单进程多角色抢麦与复杂内部调度状态。
- **取舍 3（保留轻量同步只读 `AskAgent` 处理本地辅助咨询）**：本地可选配置辅助 `agents/<id>/AGENT.md` 供主 Agent 在独立内存上下文快速获取只读第二意见，随父上下文同生共死，零额外持久化句柄与后台孤儿状态。
