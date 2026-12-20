---
id: design-system
layer: system
access: read-only
depends: []
read_when: 进入任意模块设计或开发前，确认系统单向无环分层 DAG、1 进程 1 Agent 多渠道主链路以及全局所有权与并发总则。
---

# Praxis 系统总体架构

## 1. 分层与模块依赖图（无环 DAG）

每个 Praxis 进程对应 **1 个独立自主的 Agent（`--data-dir`）**，按渠道接入至多 **1 个 Telegram 机器人**与 **1 个 QQ 官方机器人**（可同时启用），或以本地终端调试模式运行。多个独立进程加入同一 Telegram 群即可通过平台原生 Bot-to-Bot 能力像真实成员一样自然协作。

箭头表示调用方单向依赖被调用方。整套后端遵循严格无环依赖图，`core` 零外部依赖，`provider` 与 `toolcore` 完全解耦于存储和记忆实现。

```text
backend/main.go (子命令 CLI: serve / chat / init / doctor / status + 信号监听)
       |
       +-> internal/bootstrap (单向无环 DAG 装配、多渠道并发运行、RuntimeSnapshot 原子切换、逆序关闭)
                |
                +-> internal/channel (统一 Channel 接口 / SplitChunks / 流式节流降级 ThrottledStream)
                |        +-> internal/channel/telegram (纯 stdlib HTTP getMe + getUpdates 长轮询 / editMessageText 流式)
                |        +-> internal/channel/qq       (单机器人 WS 长连接 / ACK 看门狗 / markdown:auto / C2C 流式)
                |        +-> internal/channel/console  (本地终端交互调试通道)
                |
                +-> internal/daemon (分渠道主人配对 / /bindgroup / 群被动旁听与防循环跳数 / 斜杠控制 / 审批快路径 / 热重载)
                |        +-> internal/proactive (5 段 Cron 隔离调度 / 双冷却默认开启主动关怀)
                |        +-> internal/humanlike (独立可开关拟人陪伴子系统: 双模多气泡连发节奏 / 半衰期情绪与昼夜精力状态机)
                |        +-> internal/engine    (Engine / 单协程 Room / RunLoop / ObserveGroupMessage / JobRunner / ask_agent)
                |                 +-> internal/context  (视角投影与连续 user 合并 / O(1) 预算 / 边界压缩与预压缩记忆提炼)
                |                 +-> internal/toolexec (两阶段 Prepare 冻结 -> 审批 -> 只读并行/写串行 -> 溢盘)
                |                 |        +-> internal/approval (白名单 / 5m 超时人工门控 / 专用模型风险审核)
                |                 |        +-> internal/toolcore (Tool 协议 / Registry / 平面 ToolSet / PathGuard / OutputSpill)
                |                 +-> internal/modelcall (纯净 Complete/Stream / 计时装饰 / 防重复抖动退避重试)
                |                          +-> internal/provider/{anthropic,openai_chat,openai_responses}
                |
                +-> internal/tools/{fs,shell,web,memory,schedule}  (依赖 toolcore + 对应业务存储/记忆端口)
                +-> internal/skill   (SKILL.md 三级扫描、前缀缓存目录与 load_skill 工具)
                +-> internal/mcp     (7x24 服务器守护重连、list_changed 整槽替换、依赖 toolcore)
                +-> internal/memory  (ScopedView 隔离视图、原子 Markdown 与纯 Go CJK 二元组检索)
                +-> internal/storage/{transcript,sqlite}  (v:2 可分析 JSONL 与 praxis.db 顺序迁移)
                +-> internal/config  (config.yaml + secrets.env + agents/*/AGENT.md 加载校验)
                +-> internal/platform (UUIDv7 / 跨平台路径原语 / 单实例锁 / 脱敏轮转日志 / 秒表)

最底层公开共享模型：backend/core（仅依赖 Go 标准库，FanOut = 0）
```

## 2. 依赖与数据边界红线

- **零循环与底层纯净**：
  - `backend/core` 只依赖 Go 标准库，承载 `RoomMeta`、`RoomBinding`、`AgentDefinition`、`ToolDefinition`、`ModelCatalog`、`ModelCapabilities`、`TranscriptRecord`、`StreamEvent` 与 `AppError`。
  - `internal/provider` 仅依赖 `core`、官方模型 SDK 与 Go 标准库，**严禁**导入 `tools`、`storage`、`memory` 或 `config`；`internal/toolcore` 仅依赖 `core` 与 `platform`。
  - `internal/channel/telegram` 仅依赖 `core`、`config`、`channel` 与 Go 标准库 `net/http`（复用共享代理传输层），零额外第三方依赖。
  - `internal/memory` 零依赖 `storage/sqlite`，直接基于本地 Markdown 文件提供原子读写与纯 Go CJK 二元组检索。
  - `internal/bootstrap` 以严格单向 DAG 顺序构建全部依赖（`config -> platform -> storage -> memory -> skill/toolcore/tools/mcp -> provider/modelcall -> context/approval/toolexec -> engine -> proactive -> channel -> daemon`），**严禁**回调反注或反向循环依赖。
- **独立数据目录与持久化分工（默认 `~/.praxis/`，多进程通过 `--data-dir` 隔离）**：
  - `config.yaml` + `secrets.env`（`0600`）+ `agents/primary/AGENT.md`（及可选用于 `ask_agent` 的本地辅助 `agents/<id>/AGENT.md`）+ `skills/<name>/SKILL.md` 为人类可读配置与能力定义；热重载后封装为不可变 `config.Snapshot`，通过原子持有器无锁发布，单次 Run 启动时抓取冻结快照。
  - `praxis.db`（SQLite WAL + `schema_migrations`）仅存可变运行元数据：`rooms`、`room_bindings`（主键 `(channel_type, external_chat_id)`）、`schedules`、`daemon_state`（含 `tg_owner_id`、`qq_owner_openid`、心跳冷却与日计数），绝不存对话正文。
  - `transcripts/{c2c/,rooms/<roomId>/,jobs/<scheduleId>/}` 为 `v:2` 可分析追加式 JSONL，保存完整对话、群聊被动旁听消息（`group_observe`）、工具回执、压缩点、审计 `trace` 与 `run_end`。
  - `memory/{profile.md,notes/*.md,rooms/<roomId>.md,agents/<agentId>.md}` 独占记忆文件，经 `memory.ScopedView` 结构性阻断群聊触达主人私有 `profile.md` 与 `notes/*.md`。
  - `humanlike/{state.json,expressions.json,diary/*.md}` 独占私聊拟人陪伴状态与主观日记，仅对 `c2c-main` 注入 Section 2 动态区，结构性隔离于群聊房间。
  - `toolcore.PathGuard` 默认拒绝文件工具访问整个数据根目录与系统密钥目录，仅对当前 Agent 绑定的技能目录与 `tmp/tool-output/` 开放只读放行。

## 3. 核心端到端主链路

1. **启动与无环装配**：CLI 子命令解析参数后获取数据目录单实例文件锁，`bootstrap` 按 DAG 初始化日志、SQLite 迁移、记忆、技能、内置工具与后台非阻塞 MCP 监督器（2 秒快速就绪宽限，绝不因离线 MCP 阻塞启动）、共享代理 HTTP 传输、模型路由器、`Engine`、主动调度器、已启用的 `telegram` 与/或 `qq` 单机器人渠道（未启用或 `--console` 时启用 `console`）以及薄守护路由层 `daemon.Service`。
2. **私聊 C2C 对话与流式回复**：Telegram 或 QQ 收到主人私聊 -> `daemon` 按渠道核验主人白名单（`tg_owner_id` / `qq_owner_openid`，未绑定时走一次性 `/bind <code>` 配对）-> 快捷斜杠或 `/y` `/n` 审批走快路径，普通文本经短防抖合并 -> 投递 `UserTurn` 至 `c2c-main` 的单协程 `Room` -> 同步落盘用户消息 -> `RunLoop` 注入静态前缀（`AGENT.md` + 排序技能目录）与动态块（`ScopedView` 私有档案/时间/工作目录）-> 流式增量经 `ThrottledStream` 推送（Telegram `editMessageText` 上限 4000 字符；QQ 自动探测 Markdown 并平滑降级、上限 1800 字符）-> 同步落盘 `run_end`。
3. **多进程 Telegram 群协作（与单机器人 QQ 群接入）**：
   - 每个独立进程拥有自己的 `--data-dir` 与 Bot Token；在 Telegram `@BotFather` 开启 **Bot-to-Bot Communication Mode** 并关闭 **Group Privacy** 后拉入同一群。
   - 主人在群内发送 `/bindgroup [alias]` 一步绑定房间（或通过 `telegram.allowedGroupIds` 在首条消息自动绑定）；QQ 群由主人在私聊签发 `/bindgroup [alias]` 绑定码后在群内 `@机器人 /bindgroup <code>` 完成绑定。
   - 已绑定群收到消息后：`daemon` 先拦截来自同伴机器人（`SenderIsBot`）的任何 `/` 控制与 `/y` `/n` 审批；人类消息立即将该群 `botHopsSinceHuman` 归零，同伴机器人消息递增计数。
   - **未点名消息**（或超过 `groupMaxBotHops` 默认 `5` 的同伴机器人消息）走 `Engine.ObserveGroupMessage`，以 `OriginGroupObserve` 写入该群房间 JSONL 轨迹但不调用模型；**被点名消息**（`@bot_username`、回复本机器人或正文命中人设名称/别名）在预算内走 `Engine.SubmitUserTurn`（恰好等于 `groupMaxBotHops` 时注入收口提示禁止继续 `@` 其他机器人；返回 `[PASS]` 静默不发送），并在 Telegram 群内同样以 `editMessageText` 流式呈现回复。
4. **隔离定时任务与双冷却主动关怀**：
   - **定时任务**：`proactive` 到点推进 `next_run_at`（过期 `once` 超过 `missedOnceTTLMinutes` 自动跳过）-> 在 `Engine.RunJob` 独立协程启动隔离运行，写入 `transcripts/jobs/<scheduleId>/<ts>_<runId>.jsonl` 并在 `defer` 立即关闭句柄，执行遵循 `readonly | allowlist | bypass` 无人值守策略 -> 推送结果至目标房间，并向该房间邮箱投递轻量 `DeliverJobSummary` 追加单行交接上下文。
   - **主动关怀**：默认开启的定时检查在非免打扰、未达日上限且同时满足 `last_user_chat_at` 静默阈值与 `last_heartbeat_at` 冷却间隔时，向 `c2c-main` 投递 `HeartbeatTick` -> 若房间忙则直接丢弃，空闲则静默判定；返回 `[NO_REPLY]` 仅记日志不写轨迹，否则推送至在线私聊渠道并原子批次写入 `[msg(proactive), msg(assistant), run_end]` 及更新 SQLite 冷却与日计数。
5. **优雅关闭**：收到 `SIGINT`/`SIGTERM` 后，依次停止全部并发渠道接收入站 -> 停止主动调度与心跳 -> 取消全部房间活跃运行与待审批并排空关闭房间（关闭所有轨迹文件句柄）-> 关闭 MCP 服务器连接 -> 关闭 SQLite 与诊断日志 -> 释放单实例锁。

## 4. 全局所有权与并发总则

| 所有者 | 独占或保护的状态 | 并发模型与生命周期 |
| --- | --- | --- |
| `config.Holder` | 不可变热重载配置快照 `atomic.Pointer[Snapshot]` | 无锁原子读；仅 `/reload` 校验通过后整体替换 |
| `engine.Engine` | 活跃房间索引 `map[string]*Room`（`c2c-main` 常驻，群房间空闲 15 分钟可驱逐） | 短互斥锁保护索引映射；绝不持锁执行 I/O 或模型调用 |
| `engine.Room` | 单房间串行邮箱 `inbox chan roomTask`、`workDir`、`approvalMode`、活跃 `segment`、单打开 `*transcript.Log`、`Budget` | **单协程 Actor 独占全部可变状态与文件写句柄**；控制面 `CancelRoom`/`RoomStatus` 短锁无阻塞访问 |
| `channel/telegram.Channel` | 单个 Telegram Bot 的 `botID`/`botUsername`、`offset`、512-ID 去重环与 `getUpdates` 长轮询 | 单轮询协程串行消费更新并派发至 `daemon`；出站 HTTP 复用共享代理客户端无阻塞并发 |
| `channel/qq.Channel` | 单个 QQ 机器人的 WS 长连接、令牌缓存、消息去重表、Markdown 降级标记与被动 `msg_id` 窗口表 | 独立 WS 读/心跳协程；令牌与被动槽位由各自短锁保护，绝不持锁做网络 I/O |
| `toolcore.Registry` | 不可变内置工具映射 + 互斥锁保护的外部源槽位（`mcp:<server>`） | `Snapshot` 产出确定性排序的不可变平面 `ToolSet`，单次 Run 内冻结不变 |
| `mcp.Manager` | 每个启用 MCP 服务器的单监督协程与连接状态机 | 单服务器内部重连、`list_changed` 刷新与断线清槽在同一协程严格串行 |
| `approval.Gate` | 待审批表（按 `(roomID, agentID, callID)` 索引）、提示发出屏障时间戳与 5 分钟超时计时器 | 短锁保护状态转移，每个待审批项至多成功裁决一次 |
| `proactive.Scheduler` | 定时唤醒循环与主动关怀检查循环 | 定时执行派发至 `Engine.RunJob` 隔离协程，关怀检查投递 `HeartbeatTick` 至 `c2c-main` 邮箱 |
| `humanlike.Service` | 拟人运行期开关、`state.json` 内存镜像与节流更新标记 | 短锁保护内存状态，磁盘写入与后台情绪模型推理无锁异步执行且 `atomic.Bool` 串行防重入 |
