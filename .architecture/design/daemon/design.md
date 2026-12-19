---
id: design-daemon
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-CHAN-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-events, contract-error-protocol, contract-validation, design-core, design-config, design-storage, design-memory, design-skill, design-mcp, design-approval, design-engine, design-proactive, design-channel]
read_when: 修改薄入站路由器 daemon、主人配对与 /bindroom、跨机器人多@去重、斜杠控制快路径、/y /n 审批路由或 /reload 热重载时读取。
---

# 常驻守护入站与控制路由（`daemon`）设计

## 1. 职责与非职责

- **负责**：
  - 作为消息渠道与核心运行引擎之间的**薄入站与控制路由层**，不自行维护任务执行循环。
  - **主人身份认证与绑定**：校验 C2C 主人白名单（未绑定时生成 6 位一次性 `/bind <code>` 配对码）；提供 `/bindroom <alias>` 跨机器人群房间绑定（在私聊/终端签发 10 分钟可多次使用的 6 位绑定码，群内 `@BotA @BotB /bindroom <alias> <code>` 为每个收到的机器人写入 `room_bindings` 并锁定群内 `owner_member_id`）。
  - **`RoomIngress` 去重与锚点采集**：
    - 私聊 C2C 普通消息经短防抖缓冲（默认 `1200ms`）合并连发短句；`/stop` 到达时原子清空防抖缓冲；
    - 群聊多机器人消息先将每个机器人的被动 `msg_id` 采集写入 `RoomAnchorPool`，再在 `400ms` 窗口内按 **`(roomID, "owner", 剥离全部 @ 标签后的规范文本)`** 去重合并为单次 `UserTurn(MentionedAgents)`（绝不使用 AppID 隔离的原始 `member_openid` 或原始文本，绝不把 C2C 1200ms 防抖叠加到群聊 400ms 窗口上）。
  - **斜杠控制与显式审批快路径（`controls.go`）**：零延迟拦截并处理全部 16 项控制指令（`/y`、`/n`、`/bindroom`、`/reload`、`/mcp`、`/skills`、`/memory`、`/schedules`、`/compact`、`/model`、`/mode`、`/cd`、`/new`、`/stop`、`/status`、`/help`），群聊下自动剥离前缀 `@` 标签再匹配。
  - **审批锚点刷新与提示屏障**：推送 `EventApprovalNeeded` 成功后立即通知 `approval.Gate.MarkPromptDelivered`；收到群聊主人的 `@Bot /y` 或 `/n` 时，**先将这条 `/y` 消息携带的新鲜被动 `msg_id` 刷新进 `RoomAnchorPool`，再调用 `approval.Gate.Resolve`**，保证审批后的回复拥有全新 5 分钟 / 5 槽位窗口。
  - **实时事件投影与 `/reload` 热重载**：将 6 变体 `core.StreamEvent` 投影为 C2C 流式节流推送或群聊分 Agent 发送；执行 `/reload` 协调配置、人设、技能、审批、主动策略与 MCP 原子热更新。
- **不负责**：
  - 不实现 ReAct 循环、房间排队队列、历史读写或模型重试（全部委托 `design-engine`）。
  - 控制面文件与类型按真实业务语义归位于 `controls.go`，保持简洁领域命名。

## 2. 对外接口

### 构造与装配依赖

- `NewService(deps Dependencies) *Service`
  - 注入依赖：`*engine.Engine`、`*approval.Gate`、`*proactive.Scheduler`、`*channel.Hub`、`*qq.BotPool`（可选）、`*sqlite.DB`、`*memory.Store`、`*skill.Catalog`、`*mcp.Manager`、`ReloadFunc`（由 `bootstrap` 注入的热重载执行函数）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Service` | `HandleInbound(ctx context.Context, msg channel.InboundMessage)` | 渠道统一入站入口：执行认证/配对 -> 锚点采集 -> 快路径审批/斜杠 -> C2C 防抖或群 400ms 去重 -> 投递 `Engine` |
| `Service` | `HandleEvent(ev core.StreamEvent)` | 消费 `Engine` 发射的 6 变体事件：驱动 C2C `ThrottledStream`、群聊按 `AgentID` 缓冲发送、审批提示与屏障标记 |
| `Service` | `DispatchScheduledJob(ctx context.Context, job sqlite.Schedule) error` | 供 `proactive.Scheduler` 回调触发 `Engine.RunScheduledJob` 并将结果推送至目标房间 |
| `Service` | `DispatchHeartbeat(ctx context.Context) (bool, error)` | 供 `proactive.Scheduler` 回调触发 `Engine.SubmitHeartbeat` 并在非静默时推送至主人 C2C |
| `Service` | `Shutdown(ctx context.Context) error` | 清空全部未触发的防抖与去重定时器，停止新入站投递并闭合活跃流句柄 |

## 3. 依赖契约

- 消费的下层端口：`core`、`config`、`storage/sqlite`、`memory`、`skill`、`mcp`、`approval`、`engine`、`proactive`、`channel`、`channel/qq`。
- 遵守的共享契约：`contract-events`、`contract-error-protocol`（仅输出脱敏 `UserMessage` 并单点记日志）、`contract-validation`（B1 认证、去重键与斜杠词法校验）。

## 4. 核心数据结构与状态不变量

- **完整 16 项斜杠控制矩阵（`controls.go`）**：
  - 审批裁决：`/y [短码]`（同 `/approve`）、`/n [短码]`（同 `/deny`）——仅接受主人显式指令，拒绝模糊日常口语匹配；
  - 群聊与运维：`/bindroom <alias> [code]`、`/reload`、`/mcp [reconnect <name>]`、`/skills`、`/memory`、`/schedules [delete <name>]`；
  - 房间与执行：`/compact [关注点]`、`/model [provider/model [推理档位]]`、`/mode [ask|auto|bypass]`、`/cd [路径]`、`/new`、`/stop`、`/status`、`/help`。
- **群聊多 `@` 去重键不变量**：
  - QQ 平台向 `@BotA @BotB 评审方案` 的两个机器人投递的 `<@!...>` 内容与 `member_openid` 各不相同；
  - `RoomIngress` 必须先经 `room_bindings` 核验发送者等于该机器人记录的 `owner_member_id`，将逻辑发送者归一为 `"owner"`，剥离全部 `@` 标签并折叠空白，以 `(roomID, "owner", cleanText)` 为键在 `400ms` 窗口内归并 `MentionedAgents`，并逐条采集每个机器人的被动 `msg_id`。
- **防抖与 `/stop` 零竞态不变量**：`/stop` 在同一短锁内先清空该房间的 C2C `debounceBuf` 与群 `dedupBuf`，再调用 `Engine.CancelRoom(roomID)`，绝不出现 `/stop` 之后旧防抖定时器复活发出一轮旧任务的竞态。
- **群聊审批提示不变量**：群聊推送 `EventApprovalNeeded` 时明确提示 `请 @我回复 /y 放行，或 /n 拒绝`（若多待决项则附短码 `/y <id>`），因为 QQ 群网关仅投递 `@` 机器人的消息。

## 5. 关键流程与并发/异常边界

- **正常群聊多 `@` 入站流程**：`BotA/BotB 分别收到 GROUP_AT_MESSAGE_CREATE -> 各自核验 room_bindings 与 owner_member_id -> 各自 RecordGroupAnchor 写入 RoomAnchorPool -> 按 (roomID, "owner", cleanText) 合并 400ms 窗口 -> 到期后向 Engine.SubmitUserTurn 提交单次 UserTurn(MentionedAgents=[A, B])`。
- **并发与锁边界**：`Service` 内部分别以极短互斥锁保护防抖/去重定时器映射、活跃流式写入器映射与短期绑定码表；调用 `Engine`、`Channel` 或 `ReloadFunc` 均在锁外执行。
- **失败与取消边界**：单条入站或事件处理内部捕获异常并记日志一次；向用户回发错误一律调用 `core.UserMessageOf(err)`；`/reload` 校验失败时原子保持旧快照不变并向用户返回具体配置报错提示。

## 6. 代码落点

- 根路径：`backend/internal/daemon/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`daemon` 退回纯薄路由层，将全部排队与状态机移交 `engine.Room`）**：消除双层队列与状态重复，让守护层代码专注渠道认证、多机器人去重与斜杠交互。
- **取舍 2（`/y` 审批先刷群被动锚点再解除等待门控）**：审批等待可能长达数分钟，主人最初提问的 `msg_id` 可能即将过期；用主人刚刚发送 `/y` 带来的新鲜 `msg_id` 刷新 `RoomAnchorPool`，确保审批通过后的执行结果 100% 走原生被动通道送达。
