---
id: design-channel
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol, contract-validation, design-core, design-provider]
read_when: 修改多通道抽象、流式节流降级器、QQ 多机器人 BotPool、WS 心跳 ACK 监控、群聊被动锚点池或终端调试通道时读取。
---

# 多消息渠道与 QQ 机器人池（`channel`）设计

## 1. 职责与非职责

- **负责**：
  - 定义与平台无关的统一渠道抽象（`ChannelHub`、`RoomTransport`、`InboundMessage`、`StreamWriter`、`Attachment` 多模态预留槽）与通用文本分段及流式节流降级器（`ThrottledStream`）。
  - `channel/qq`：实现支持 **1 至 5 个 QQ 官方机器人**的 `BotPool`（每个机器人内部持有独立访问令牌刷新器、WebSocket 长连接、幂等去重与**心跳 ACK 存活看门狗**），并在池内维护私有群聊被动锚点池以管理每个 `(roomID, botID)` 的 4 分 30 秒有效窗口 / 5 次被动 `msg_id` 锚点。
  - 在同一 `RoomTransport` 抽象下无缝支持**双群聊交付模式**：
    - **模式 A（多机器人真头像）**：优先使用发言 Agent 所绑机器人的新鲜被动锚点直发；若该机器人暂无新鲜锚点，默认借用同房间其他有效被动锚点并加 `【<AgentName>】\n` 零丢失中继兜底（不消耗稀缺月度主动推送额度，仅当显式配置 `allowProactiveFallback: true` 时才尝试主动推送）；
    - **模式 B（单机器人多角色兜底）**：全部房间 Agent 共享唯一机器人，自动加 `【<AgentName>】\n` 署名并向引擎回报剩余 `msg_seq` 槽位。
  - 实现健壮的 QQ 私聊流式与 `markdown: auto` 自动能力探测缓存，并在首帧失败时回退纯文本且杜绝流式降级产生重复气泡。
  - `channel/console`：提供纯标准库本地终端交互调试通道（`praxis chat`）。
- **不负责**：
  - 不负责主人配对业务逻辑、跨机器人多 `@` 400ms 去重合并、斜杠指令路由或 LLM 调度（归属 `design-daemon` 与 `design-engine`）。
  - 严禁直接导入 `storage`、`memory`、`engine` 或 `tools`。

## 2. 对外接口

### 构造与装配依赖

- `NewHub(channels ...Channel) *Hub`：统一启停与按 `(channelType, roomKind)` 路由出站投递。
- `qq.NewBotPool(cfg config.QQConfig, httpClient *http.Client) *BotPool`：注入 1..5 机器人配置与共享代理 HTTP 客户端，初始化内部群聊被动锚点池。
- `console.NewChannel(in io.Reader, out io.Writer, handler InboundHandler) *Channel`：构造本地终端交互通道。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Channel`（接口） | `Start(ctx context.Context) error` | 启动渠道连接或终端读取循环直至 `ctx` 取消 |
| `Channel`（接口） | `SendText(ctx context.Context, target OutboundTarget, text string) error` | 发送完整纯文本或 Markdown 文本，自动按平台限长分段 |
| `Channel`（接口） | `OpenC2CStream(ctx context.Context, target OutboundTarget) (StreamWriter, error)` | 为私聊开启流式回复句柄（不支持流式的渠道自动回退完整发送） |
| `channel` | `NewThrottledStream(writer StreamWriter, fallback func(string) error, interval time.Duration, maxRunes int) *ThrottledStream` | 通用流式节流降级器：按节流间隔推送、超 1800 字先分段，且**一旦首帧已送达绝不重复回退整段发送** |
| `qq.BotPool` | `HarvestAnchor(roomID, botID, groupOpenID, msgID string, receivedAt time.Time)` | 采集并刷新 `(roomID, botID)` 的最新被动回复锚点（上限 `msg_seq = 5`，有效窗口 `4m30s`） |
| `qq.BotPool` | `RemainingAnchorSlots(roomID string) int` | 查询房间内所有机器人当前剩余有效被动回复槽位总和，供单机器人与多机器人配额感知 |
| `qq.BotPool` | `SendAsAgent(ctx context.Context, roomID, agentID, agentName, text string, allowProactiveFallback bool) error` | 按“原生被动锚点 -> 可选主动 -> 零丢失借锚点带署名中继”三级策略向 QQ 群可靠发送 |
| `qq.BotPool` | `Send(ctx context.Context, target channel.OutboundTarget, text string) error` | 实现 `channel.Channel`，路由到指定机器人的单聊或群聊发送接口并同步被动锚点序号 |
| `qq.BotPool` | `BeginStream(ctx context.Context, target channel.OutboundTarget) (channel.StreamWriter, error)` | 实现 `channel.Channel`，仅对单聊开启 C2C 原生流式回复句柄，群聊返回 `nil` |
| `qq.BotPool` | `BindRoom(roomID, botID, groupOpenID string)` | 注册逻辑群房间与指定机器人 `group_openid` 的映射关系，供主动回退与路由查找 |
| `qq.BotPool` | `PrimaryBotID() string` | 返回主机器人 ID（优先取 `primary`，否则取首个已启用机器人） |
| `qq.BotPool` | `EnabledCount() int` | 返回池中已启用的 QQ 机器人数量 |
| `qq.BotPool` | `GroupDedupWindow() time.Duration` | 返回群聊跨机器人多 `@` 合并去重时间窗 |
| `qq.BotPool` | `AllowProactiveFallback() bool` | 返回配置中默认的群聊主动回退开关 |
| `qq` | `StripAllMentions(raw string) string` | 剥离 QQ 群消息中的全部 `@` 标签并规范化空白，供跨机器人多 `@` 去重键生成 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/provider`（仅复用 `NewHTTPTransport`）、Go 标准库与纯 Go WebSocket 库。
- 遵守的共享契约：`contract-error-protocol`（平台异常收口为 `ErrUpstream(channel_error)`）、`contract-validation`（B1 网关入站基础校验与幂等去重）。

## 4. 核心数据结构与状态不变量

- **`InboundMessage`（多模态就绪）**：`{ ChannelType, BotID, ChatKind ("c2c"|"group"), ExternalChatID, SenderID, MessageID, RawContent, Attachments []Attachment, ReceivedAt }`。
- **WS 心跳 ACK 看门狗不变量（`qq/gateway.go`）**：每个机器人网关连接维护 `awaitingACK bool`；发出 `opHeartbeat` 前若上一次心跳仍未收到 `opHeartbeatACK`，立即判定僵死半开连接并主动关闭触发指数退避重连（优先 `Resume`，失效自动 `Identify`）。
- **`markdown: auto` 探测缓存不变量**：默认开启自动探测；每个机器人首次尝试 Markdown 发送若遭平台权限拒绝，立即缓存 `markdownSupported = false` 并在首帧自动以 `content_type: "text"` 重试，后续消息直接纯文本直出，避免每片流式更新浪费 `msg_seq` 与 RTT。
- **杜绝重复气泡不变量（`ThrottledStream`）**：发送前强制按 `qqMaxMessageRunes`（1800 字符）切分；`Finish` 仅在 `streamMsgID == ""`（从未有任意流式帧被平台接受）时允许降级调用 `SendText`，一旦已产生有效气泡则只能更新闭合或发送续段，绝不重复发两遍同一内容。
- **内部被动锚点池有效期不变量**：池内私有群聊锚点表仅消费 `time.Since(receivedAt) < 4m30s` 且 `usedSeq < 5` 的锚点，原子递增 `msg_seq` 并在每次预留前加短锁防止并发撞号。

## 5. 关键流程与并发/异常边界

- **QQ 群多机器人交付流程**：`SendAsAgent(ctx, roomID, agentID, agentName, text, allowProactiveFallback)` -> 1. 尝试消耗 `(roomID, agentBotID)` 新鲜锚点直发（真头像、0 主动配额）-> 2. 若无可用锚点且 `allowProactiveFallback == true` 则尝试主动推 -> 3. 默认零丢失回退：查找同 `roomID` 内其他任意机器人的新鲜锚点，以 `【<agentName>】\n<text>` 发出。
- **并发与锁边界**：`BotPool` 为每个机器人运行独立 WS 读/心跳协程；各机器人内部令牌刷新器按机器人独立单锁提前刷新 AccessToken；内部被动锚点池与 `markdownSupported` 缓存由各自短锁保护，绝不持锁发起 HTTP 请求。
- **失败与取消边界**：QQ API 返回限流或网络错误时记录脱敏日志并归类 `ErrUpstream(channel_error)`；收到停机 `ctx.Done()` 时立即向全部 WS 连接发送关闭帧并等待读协程退出。

## 6. 代码落点

- 根路径：`backend/internal/channel/`（含 `qq/` 与 `console/`，具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（利用 QQ 单条多 `@` 同时发放多个被动 `msg_id` 的机制 + 零丢失借锚点中继）**：既让被 `@` 的多位机器人拥有独立真头像与充足 5 次回复配额，又让中途被同伴拉入讨论的未 `@` 机器人绝不丢消息、绝不烧毁每月仅数次的群主动额度。
- **取舍 2（单机器人与多机器人共用同一 `RoomTransport` 接口）**：用户前期只申请 1 个 QQ 机器人也能立即体验多 Agent 群协作，后续随时扩充到 2-5 个机器人只需修改 `config.yaml` 与重新 `/bindroom`，引擎代码零改动。
