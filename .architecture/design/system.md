---
id: design-system
layer: system
access: read-only
depends: []
read_when: 进入任意模块设计或开发前，确认系统单向无环分层 DAG、多房间与多机器人主链路以及全局所有权与并发总则。
---

# Praxis 系统总体架构

## 1. 分层与模块依赖图（无环 DAG）

箭头表示调用方单向依赖被调用方。整套后端遵循严格无环依赖图，`core` 零外部依赖，`provider` 与 `toolcore` 完全解耦于存储和记忆实现。

```text
backend/main.go (子命令 CLI: serve / chat / init / doctor / status + 信号监听)
       |
       +-> internal/bootstrap (单向无环 DAG 装配、RuntimeSnapshot 原子切换、逆序关闭)
                |
                +-> internal/channel (统一 Channel / RoomTransport / 流式节流降级)
                |        +-> internal/channel/qq      (BotPool 1..5 机器人 / WS ACK 监控 / RoomAnchorPool)
                |        +-> internal/channel/console (本地终端交互调试通道)
                |
                +-> internal/daemon (主人白名单与配对 / RoomIngress 去重与锚点采集 / 斜杠控制 / 审批快路径 / 热重载)
                |        +-> internal/proactive (5 段 Cron 隔离调度 / 双冷却默认开启主动关怀)
                |        +-> internal/engine    (Engine / 单协程 Room / FloorController / RunLoop / JobRunner / ask_agent)
                |                 +-> internal/context  (BuildForAgent 视角投影 / O(1) 预算 / 边界压缩与预压缩记忆提炼)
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
  - `backend/core` 只依赖 Go 标准库，承载 `RoomMeta`、`AgentSpec`、`ToolDefinition`、`ModelCatalog`、`ModelCapabilities`、`TranscriptRecord`、`StreamEvent` 与 `AppError`。
  - `internal/provider` 仅依赖 `core`、官方模型 SDK 与 Go 标准库，**严禁**导入 `tools`、`storage`、`memory` 或 `config`；`internal/toolcore` 仅依赖 `core` 与 `platform`。
  - `internal/memory` 零依赖 `storage/sqlite`，直接基于本地 Markdown 文件提供原子读写与纯 Go CJK 二元组检索。
  - `internal/bootstrap` 以严格单向 DAG 顺序构建全部依赖（`config -> platform -> storage -> memory -> skill/toolcore/tools/mcp -> provider/modelcall -> context/approval/toolexec -> engine -> proactive -> daemon -> channel`），**严禁**回调反注或反向循环依赖。
- **数据目录与持久化分工（`~/.praxis/`）**：
  - `config.yaml` + `secrets.env`（`0600`）+ `agents/<id>/AGENT.md` + `skills/<name>/SKILL.md` 为人类可读配置与能力定义；热重载后封装为不可变 `RuntimeSnapshot`，通过 `atomic.Pointer` 无锁发布，单次 Run 启动时抓取冻结快照。
  - `praxis.db`（SQLite WAL + `schema_migrations`）仅存可变运行元数据：`rooms`、`room_bindings`、`schedules`、`kv_state`，绝不存对话正文。
  - `transcripts/{c2c/,rooms/<roomId>/,jobs/<scheduleId>/}` 为 `v:2` 可分析追加式 JSONL，保存完整对话、工具回执、压缩点、审计 `trace` 与 `run_end`。
  - `memory/{profile.md,notes/*.md,rooms/<roomId>.md,agents/<agentId>.md}` 独占记忆文件，经 `memory.ScopedView` 结构性阻断群聊触达主人私有 `profile.md` 与 `notes/*.md`。
  - `toolcore.PathGuard` 默认拒绝文件工具访问整个 `~/.praxis/` 数据根目录与系统密钥目录，仅对当前 Agent 绑定的技能目录与 `tmp/tool-output/` 开放只读放行。

## 3. 核心端到端主链路

1. **启动与无环装配**：CLI 子命令解析参数后获取单实例文件锁，`bootstrap` 按 DAG 初始化日志、SQLite 迁移、记忆、技能、内置工具与后台非阻塞 MCP 监督器（2 秒快速就绪宽限，绝不因离线 MCP 阻塞启动）、模型路由器、`Engine`、调度器、守护路由器与 `ChannelHub`（`qq.BotPool` + 可选终端通道）。
2. **私聊 C2C 对话与流式回复**：主机器人收到主人私聊 -> `daemon` 验证主人白名单（未绑定时走一次性 `/bind` 配对）-> 快捷斜杠或 `/y` `/n` 审批走快路径，普通文本经短防抖合并 -> 投递 `UserTurn` 至 `c2c-main` 的单协程 `Room` -> 同步落盘用户消息 -> `RunLoop` 注入静态前缀（`AGENT.md` + 排序技能目录）与动态块（`ScopedView` 私有档案/时间/工作目录）-> 流式增量经节流器推送（自动探测 Markdown 权限，失败平滑降级不重复发泡）-> 同步落盘 `run_end`。
3. **QQ 群多 Agent 协作**：主人通过 `/bindroom <alias>` 将 1 至 5 个 QQ 机器人的群标识绑定到同一逻辑房间 -> 群内 `@BotA @BotB <内容>` 在 `RoomIngress` 按 `(roomID, owner, 剥离@后的规范文本)` 于 400ms 窗口去重合并，同时将各机器人收到的被动 `msg_id` 采集进 `RoomAnchorPool` -> 投递单次 `UserTurn(MentionedAgents)` 至该群 `Room` -> `FloorController` 驱动轮流发言与 `handoff`/`freeform` 内部总线接力，每位 Agent 经 `context.BuildForAgent` 获得第一人称视角并合并连续 `user` 消息 -> 出站优先使用该 Agent 所绑机器人的新鲜被动锚点以真头像直发，无锚点时默认借用同房间有效被动锚点并加 `【角色名】` 中继兜底 -> 主人新消息或 `/stop` 立刻抢占清空剩余接力。
4. **隔离定时任务与双冷却主动关怀**：
   - **定时任务**：`proactive` 到点推进 `next_run_at`（过期 `once` 超过 `missedOnceTtlMinutes` 自动跳过）-> 在 `Engine.JobRunner` 独立协程启动隔离运行，写入 `transcripts/jobs/<scheduleId>/<ts>_<runId>.jsonl` 并在 `defer` 立即关闭句柄，执行遵循 `readonly | allowlist | bypass` 无人值守策略 -> 推送结果至目标房间，并向该房间邮箱投递轻量 `DeliverJobSummary` 追加单行交接上下文。
   - **主动关怀**：默认开启的定时检查在非免打扰、未达日上限且同时满足 `last_user_chat_at` 静默阈值与 `last_heartbeat_at` 冷却间隔时，向 `c2c-main` 投递 `HeartbeatTick` -> 若房间忙则直接丢弃，空闲则静默判定；返回 `[NO_REPLY]` 仅记日志不写轨迹，否则推送并原子批次写入 `[msg(proactive), msg(assistant), run_end]` 及更新 SQLite 冷却与日计数。
5. **优雅关闭**：收到 `SIGINT`/`SIGTERM` 后，依次停止通道接收入站 -> 停止主动调度与心跳 -> 取消全部房间活跃运行与待审批并排空关闭房间（关闭所有轨迹文件句柄）-> 关闭 MCP 服务器连接 -> 关闭 SQLite 与诊断日志 -> 释放单实例锁。

## 4. 全局所有权与并发总则

| 所有者 | 独占或保护的状态 | 并发模型与生命周期 |
| --- | --- | --- |
| `bootstrap.Runtime` | 不可变热重载快照 `atomic.Pointer[RuntimeSnapshot]` | 无锁原子读；仅 `/reload` 校验通过后整体替换 |
| `engine.Engine` | 活跃房间索引 `map[string]*Room`（`c2c-main` 常驻，其余可空闲驱逐） | 短互斥锁保护索引映射；绝不持锁执行 I/O 或模型调用 |
| `engine.Room` | 单房间串行邮箱 `inbox chan roomTask`、`workDir`、`approvalMode`、活跃 `segment`、单打开 `*transcript.Log`、`FloorController` | **单协程 Actor 独占全部可变状态与文件写句柄**；控制面 `CancelActive`/`ResolveApproval`/`Status` 短锁无阻塞访问 |
| `channel/qq.BotPool` | 1..5 个机器人 WS 连接、`TokenProvider`、消息去重表、`RoomAnchorPool` | 每机器人独立读/写/心跳协程；`RoomAnchorPool` 短锁保护锚点消耗 |
| `toolcore.Registry` | 不可变内置工具映射 + 互斥锁保护的外部源槽位（`mcp:<server>`） | `SnapshotForAgent` 产出确定性排序的不可变平面 `ToolSet`，单次 Run 内冻结不变 |
| `mcp.Manager` | 每个启用 MCP 服务器的单监督协程与连接状态机 | 单服务器内部重连、`list_changed` 刷新与断线清槽在同一协程严格串行 |
| `approval.Gate` | 待审批表（按 `(roomID, approvalID)` 索引）、提示发出屏障时间戳与 5 分钟超时计时器 | 短锁保护状态转移，每个待审批项至多成功裁决一次 |
| `proactive.Scheduler` | 定时唤醒循环与主动关怀检查循环 | 定时执行派发至 `JobRunner` 隔离协程，关怀检查投递 `HeartbeatTick` 至 `c2c-main` 邮箱 |
