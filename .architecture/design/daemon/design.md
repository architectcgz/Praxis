---
id: design-daemon
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-CHAN-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-events, contract-error-protocol, contract-validation, design-core, design-config, design-storage, design-memory, design-skill, design-mcp, design-approval, design-engine, design-proactive, design-channel]
read_when: 修改薄入站路由器 daemon、分渠道主人配对与 /bindgroup、群被动旁听与防循环跳数护栏、斜杠控制快路径、/y /n 审批路由或 /reload 热重载时读取。
---

# 常驻守护入站与控制路由（`daemon`）设计

## 1. 职责与非职责

- **负责**：
  - 作为并发消息渠道（`telegram`、`qq`、`console`）与核心运行引擎之间的**薄入站与控制路由层**，不自行维护任务执行循环。
  - **分渠道主人身份认证与配对**：分别为每个启用渠道维护主人身份（`tg_owner_id` 对应 `telegram`，`qq_owner_openid` 对应 `qq`；优先读取 `config.yaml` 静态配置，否则落盘于 `daemon_state`），未绑定时在日志生成 6 位一次性 `/bind <code>` 配对码完成绑定。
  - **群房间绑定（`/bindgroup` + `telegram.allowedGroupIds`）**：
    - Telegram 群：已绑定主人直接在目标群发送 `/bindgroup [alias]` **一步完成绑定**；若群 ID 已列入 `telegram.allowedGroupIds`，收到首条群消息时自动创建并绑定逻辑房间；
    - QQ 群：主人在私聊或终端发送 `/bindgroup [alias]` 生成 10 分钟有效 6 位绑定码，随后在 QQ 群 `@机器人 /bindgroup <alias> <code>` 绑定 `(qq, group_openid)` 并锁定 `owner_member_id`（若发送者已是 QQ 授权主人，也支持在群内直接一步 `@机器人 /bindgroup [alias]`）。
  - **群聊 Bot-to-Bot 协作路由与人类优先防循环护栏**：
    - **严格权限隔离**：来自同伴机器人（`SenderIsBot == true`）的消息一律无权触发 `/` 斜杠控制或 `/y` / `/n` 审批裁决；
    - **每群跳数计数器（`botHopsSinceHuman`）**：群内任何人类消息到达立即将其重置为 `0`；每条同伴机器人消息使其递增；
    - **点名判定**：满足 `msg.AddressedToMe`（通道识别的 `@bot_username`、`/cmd@bot_username`、reply-to-me）或消息正文命中本进程 `primary` Agent 的 `Name` / `Aliases` 即判定为触发本 Agent；
    - **被动旁听 vs 触发发言**：未点名本机器人的消息，以及 `botHopsSinceHuman > groupMaxBotHops`（默认 `5`）的同伴机器人消息，全部路由至 `Engine.ObserveGroupMessage`（仅落盘 `OriginGroupObserve` 完整上下文，消耗 0 次模型调用）；在预算内被点名的消息路由至 `Engine.SubmitUserTurn`（携带 `Speaker: msg.SenderName` 与群身份协作提示；当 `botHopsSinceHuman == groupMaxBotHops` 时额外注入收口提示，要求本轮直接总结、不再 `@` 其他机器人）。
  - **私聊防抖与多渠道双向流式投影**：私聊普通消息按渠道防抖窗口（Telegram 默认 `800ms`、QQ 默认 `1200ms`）合并连发短句；`/stop` 到达时原子清空防抖缓冲；将 6 变体 `core.StreamEvent` 投影为 `ThrottledStream` 流式输出（Telegram 私聊与群聊均启用流式 `editMessageText`，QQ C2C 启用流式回复）。
  - **斜杠控制与显式审批快路径（`controls.go`）**：零延迟拦截并处理全部 16 项主人控制指令，审批推送成功后立即调用 `Engine.MarkApprovalDelivered` 设定顺序屏障；执行 `/reload` 协调配置、人设、技能、审批、主动策略与 MCP 原子热更新。
- **不负责**：
  - 不实现 ReAct 循环、房间排队队列、历史读写或模型重试（全部委托 `design-engine`）。
  - 控制面文件与类型按真实业务语义归位于 `controls.go`，保持简洁领域命名。

## 2. 对外接口

### 构造与装配依赖

- `NewService(deps Dependencies) *Service`
  - 注入依赖：`*config.Holder`、`*engine.Engine`、`*sqlite.Database`、`*memory.Store`、`SkillStore`、`*mcp.Manager`、`Channels []channel.Channel`（并发运行的全部已启用渠道）、可选机器人身份查询接口/回调（用于读取 Telegram `BotUsername`）、`Reload ReloadFunc`（由 `bootstrap` 注入的热重载函数）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Service` | `Init(ctx context.Context) error` | 加载分渠道主人绑定状态（未绑定时生成配对码），确保默认 `c2c-main` 就绪 |
| `Service` | `PrintStartupBanner()` | 输出当前启用的渠道、配对码（若未绑定）与运行摘要 |
| `Service` | `HandleInbound(msg channel.InboundMessage)` | 渠道统一入站入口：分渠道主人鉴权与 `/bind` -> 群权限与 `SenderIsBot` 隔离 -> 快路径审批/斜杠 -> 私聊防抖或群被动旁听/跳数裁决 -> 投递 `Engine` |
| `Service` | `DispatchScheduledJob(ctx context.Context, job core.Schedule) error` | 供 `proactive.Scheduler` 回调触发 `Engine.RunJob` 并将结果推送至目标房间绑定渠道或默认在线私聊渠道 |
| `Service` | `DispatchHeartbeat(ctx context.Context, info proactive.HeartbeatInfo) (bool, error)` | 供 `proactive.Scheduler` 回调触发 `Engine.SubmitHeartbeat` 并在非静默时推送至在线私聊渠道 |
| `Service` | `Shutdown(ctx context.Context) error` | 清空全部未触发的防抖定时器，停止新入站投递并等待在途后台发送收尾 |

## 3. 依赖契约

- 消费的下层端口：`core`、`config`、`storage/sqlite`、`memory`、`skill`、`mcp`、`approval`、`engine`、`proactive`、`channel`、`channel/telegram`、`channel/qq`。
- 遵守的共享契约：`contract-events`、`contract-error-protocol`（仅输出脱敏 `UserMessage` 并单点记日志）、`contract-validation`（B1 认证、群防循环门控与斜杠词法校验）。

## 4. 核心数据结构与状态不变量

- **完整 16 项主人斜杠控制矩阵（`controls.go`）**：
  - 审批裁决：`/y [短码]`（同 `/approve`）、`/n [短码]`（同 `/deny`）——仅接受人类主人显式指令，拒绝模糊日常口语与一切 `SenderIsBot` 消息；
  - 群绑定与运维：`/bindgroup [别名 [绑定码]]`、`/reload`、`/mcp [reconnect <name>]`、`/skills`、`/memory`、`/schedules [delete|pause|resume <name>]`；
  - 房间与执行：`/compact [关注点]`、`/model [provider/model [推理档位]]`、`/mode [ask|auto|bypass]`、`/cd [路径]`、`/new`、`/stop`、`/status`、`/help`。
- **分渠道主人与群授权不变量**：
  - 私聊渠道严格按 `(msg.Channel, msg.SenderID)` 核对对应渠道的主人 ID（`tg_owner_id` / `qq_owner_openid`），绝不跨渠道混用身份；
  - 群聊审批与控制仅认可人类主人（Telegram 核对 `SenderID == tg_owner_id && !SenderIsBot`，QQ 核对 `SenderID == binding.OwnerMemberID`）。
- **人类优先防循环不变量（`groupMaxBotHops`）**：
  - 按 `roomID` 维护 `botHopsSinceHuman int`（默认上限 `5`）；
  - 任何 `!msg.SenderIsBot` 群消息将计数器原子清零；
  - 同伴机器人消息使计数器加 `1`：若 `hops > limit` 降级为 `ObserveGroupMessage`；若 `hops == limit` 且点名本 Agent，在 `UserTurn.ExtraSystemHint` 中注入明确收口指令（本轮给出结论且禁止再 `@` 其他机器人）。
- **防抖与 `/stop` 零竞态不变量**：`/stop` 在同一短锁内先清空该房间的私聊 `debounceBuf` 并递增代数，再调用 `Engine.CancelRoom(roomID)`，绝不出现 `/stop` 之后旧防抖定时器复活发出一轮旧任务的竞态。

## 5. 关键流程与并发/异常边界

- **Telegram 群协作消息路由流程**：`收到群消息 -> 核验 room_bindings（未绑定时检查主人 /bindgroup 或 telegram.allowedGroupIds 自动绑定）-> 若为人类主人且为 `/` 控制指令走快路径 -> 拦截 SenderIsBot 的 `/` 指令 -> 按 !SenderIsBot 重置或递增 botHopsSinceHuman -> 判断是否点名（AddressedToMe 或命中 Name/Aliases）-> 未点名或超跳数调 Engine.ObserveGroupMessage；点名且在预算内调 Engine.SubmitUserTurn（开启群聊 ThrottledStream 实时刷新回复，遇到 [PASS] 静默不发）`。
- **并发与锁边界**：`Service` 内部分别以极短互斥锁保护私聊防抖缓冲、每群跳数计数表、主人身份缓存与短期 QQ 群绑定码表；调用 `Engine`、`Channel` 或 `ReloadFunc` 均在锁外执行。
- **失败与取消边界**：单条入站或事件处理内部捕获异常并记日志一次；向用户回发错误一律调用 `core.UserMessageOf(err)`；`/reload` 校验失败时原子保持旧快照不变并向用户返回具体配置报错提示。

## 6. 代码落点

- 根路径：`backend/internal/daemon/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`daemon` 退回纯薄路由层，支持多渠道并发共存）**：同一进程可同时在线服务 Telegram 与 QQ，各自独立配对主人并共享同一 `c2c-main` 伴侣记忆与房间引擎，路由清晰无冗余队列。
- **取舍 2（群聊被动旁听 + 人类优先 `groupMaxBotHops` 护栏）**：未点名消息以零 LLM 成本写入本地轨迹，既让多进程群里的每个 Agent 始终掌握完整前情，又通过人类清零的跳数硬上限与同伴机器人禁控权限杜绝死循环与越权操作。
