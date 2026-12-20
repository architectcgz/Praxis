---
id: design-channel
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol, contract-validation, design-core, design-provider]
read_when: 修改多通道抽象、流式节流降级器、Telegram 长轮询通道、单机器人 QQ 通道或终端调试通道时读取。
---

# 多消息渠道（`channel`）设计

## 1. 职责与非职责

- **负责**：
  - 定义平台无关的统一渠道抽象（`Channel`、`StreamWriter`、`InboundMessage`、`OutboundTarget`、`Attachment` 多模态预留槽）与通用文本分段（`SplitChunks`）及流式节流降级器（`ThrottledStream`）。
  - **`channel/telegram`（`client.go` + `poller.go`）**：基于纯 Go 标准库 `net/http`（零新增外部依赖，复用全局共享代理传输）实现 Telegram Bot API 单机器人通道：
    - 启动通过 `getMe` 发现自身身份（`botID`、`botUsername`、`botFirstName`），随后运行 `getUpdates` 长轮询（`timeout=30`、无需公网 IP、`offset` 推进、512-ID 去重、HTTP 429 `retry_after` 退避）；
    - 原生支持 `@BotFather` **Bot-to-Bot Communication Mode** 与 **Group Privacy OFF**：准确识别 `SenderIsBot`、可读 `SenderName`、`AddressedToMe`（私聊恒为 `true`；群聊识别 `@bot_username` 实体、`/cmd@bot_username` 与 `reply_to_message` 回复本机器人），剥离指向本机器人的 `@` 标签时完整保留对同伴机器人的 `@other_bot` 点名；
    - 提供单聊与群聊通用的 `sendMessage` 分段回复（上限 `MaxMessageRunes = 4000`，首段携带 `reply_parameters` 与关闭链接预览）及 `editMessageText` 流式原地刷新（`BeginStream`）。
  - **`channel/qq`（`client.go` + `gateway.go`）**：实现单机器人 QQ 官方通道（`qq.Channel`），内置令牌提前刷新、WebSocket 长连接、**心跳 ACK 存活看门狗**、幂等去重、`markdown: auto` 探测缓存降级、1800 字符 C2C 流式回复，以及 4 分 30 秒被动 `msg_id` 过期后自动改走主动接口送达。
  - **`channel/console`（`console.go`）**：提供纯标准库本地终端交互调试通道（`praxis chat` 与 `--console`）。
- **不负责**：
  - 不负责主人配对业务逻辑、`/bindgroup` 群绑定、群聊被动旁听与 `groupMaxBotHops` 跳数护栏、斜杠指令路由或 LLM 调度（归属 `design-daemon` 与 `design-engine`）。
  - 严禁直接导入 `storage`、`memory`、`engine` 或 `tools`。

## 2. 对外接口

### 构造与装配依赖

- `telegram.New(cfg config.TelegramConfig, httpClient *http.Client) *telegram.Channel`：注入 Telegram 单机器人配置与复用代理的 HTTP 客户端。
- `qq.New(cfg config.QQConfig, httpClient *http.Client) *qq.Channel`：注入单机器人 QQ 配置与共享代理 HTTP 客户端。
- `console.New(in io.Reader, out io.Writer) *console.Channel` / `console.NewGroup(in io.Reader, out io.Writer, groupID string) *console.Channel`：构造本地终端私聊或模拟群聊调试通道。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Channel`（接口） | `Name() string` | 返回稳定渠道标识（`"telegram"` / `"qq"` / `"console"`） |
| `Channel`（接口） | `Run(ctx context.Context, onMessage func(InboundMessage)) error` | 启动长轮询、WS 长连接或终端读取循环直至 `ctx` 取消 |
| `Channel`（接口） | `Send(ctx context.Context, target OutboundTarget, text string) error` | 发送完整文本并按平台字符上限自动分段 |
| `Channel`（接口） | `BeginStream(ctx context.Context, target OutboundTarget) (StreamWriter, error)` | 开启流式回复句柄（不支持流式的目标返回 `nil`，由调用方回退 `Send`） |
| `channel` | `NewThrottledStream(ctx, ch, target, interval, maxRunes) *ThrottledStream` | 通用流式节流降级器：按节流间隔推送、超限保护，且**一旦首帧已送达绝不重复回退整段发送** |
| `channel` | `SplitChunks(text string, maxRunes int) []string` | 按自然边界拆分超长回复文本 |
| `telegram.Channel` | `BotUsername() string` / `BotDisplayName() string` | 暴露 `getMe` 发现的机器人用户名（小写）与展示名，供群提示与点名识别使用 |
| `telegram` | `MaxMessageRunes = 4000` | Telegram 单条消息与单流式气泡字符上限常量 |
| `qq` | `MaxMessageRunes = 1800` | QQ 单条消息与单 C2C 流式气泡字符上限常量 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/config`、`backend/internal/provider`（仅复用 `NewHTTPTransport`）、Go 标准库（`telegram` 与 `console` 零第三方依赖，`qq` 使用纯 Go WebSocket 库）。
- 遵守的共享契约：`contract-error-protocol`（平台异常收口为 `ErrUpstream(channel_error)`）、`contract-validation`（B1 渠道入站基础校验与幂等去重）。

## 4. 核心数据结构与状态不变量

- **`InboundMessage`**：`{ Channel, MessageID, SenderID, SenderName, SenderIsBot, ReplyTarget, GroupID, GroupTitle, Text, Attachments []Attachment, ReceivedAt, ReplyAnchor, IsGroup, AddressedToMe, Interactive }`，提供 `ReplyTo() OutboundTarget` 构造对应被动回复目标。
- **`OutboundTarget`**：`{ Channel, TargetID, GroupID, IsGroup, ReplyAnchor }`。
- **Telegram 长轮询与入站不变量（`telegram/poller.go`）**：
  - 严格忽略来自本机器人自身的消息（`msg.From.ID == botID`）；
  - 群消息（`group`/`supergroup`）解析 `text` 或 `caption` 与附件元信息（`photo`/`document`/`voice`/`audio`），组装可读 `SenderName`（`first_name last_name (@username)`），标记 `SenderIsBot = msg.From.IsBot`；
  - `AddressedToMe` 在私聊恒为 `true`，在群聊中当且仅当实体命中 `@<botUsername>`、`/cmd@<botUsername>` 或 `reply_to_message.from.id == botID` 时由通道置 `true`（`daemon` 还可追加人设名称/别名匹配）；
  - 文本规范化：剥离指向本机器人的 `@<botUsername>` 时保留对其他机器人的 `@other_bot`；`/cmd@<botUsername>` 归一为 `/cmd`，`/cmd@<other_bot>` 明确判为非本机器人触发。
- **Telegram 双向流式不变量（`telegram/client.go`）**：`BeginStream` 同时支持私聊与群聊。首次收到非空 `Update` 前尽力发送 `sendChatAction(typing)`，随后通过 `sendMessage` 创建消息气泡并用 `editMessageText` 节流原地更新（上限 4000 字符，遇到 `"message is not modified"` 视为正常无错）；`Finish` 收尾更新气泡并将超出 4000 字符的尾部通过 `sendMessage` 续发；HTTP 429 严格遵循 `parameters.retry_after` 重试。
- **QQ 单机器人稳定性不变量（`qq/client.go` & `qq/gateway.go`）**：
  - **WS 心跳 ACK 看门狗**：发出 `opHeartbeat` 前若上一次心跳未收到 `opHeartbeatACK`，主动断开僵死半开连接并指数退避重连（优先 `Resume`，失效自动 `Identify`）；
  - **`markdown: auto` 探测缓存**：首次 Markdown 被拒即原子缓存 `markdownDisabled = true` 并在首帧自动纯文本重试，后续直出纯文本；
  - **4 分 30 秒被动 `msg_id` 窗口**：发送前校验 `time.Since(receivedAt) < 4m30s` 且未用尽序列号，过期或耗尽时在 C2C 场景自动回退主动推送；
  - **杜绝重复气泡（`ThrottledStream`）**：`Finish` 仅在 `streamAccepted == false` 时允许回退调用 `Channel.Send`，一旦首帧已送达绝不重发整段。

## 5. 关键流程与并发/异常边界

- **Telegram 群协作消息收发流程**：`getUpdates` 收到群消息 -> 过滤自身并 512-ID 去重 -> 填充 `SenderName`、`SenderIsBot`、`AddressedToMe` 与 `ReplyAnchor(message_id)` -> 交给 `daemon.HandleInbound` -> 若触发本 Agent 回复，经 `BeginStream` 创建回复气泡并流式 `editMessageText` 实时刷新，闭合时自动发送超长续段。
- **并发与锁边界**：`telegram.Channel` 单轮询协程推进 `offset` 与去重环，身份字段通过短锁或原子读写；`qq.Channel` 令牌刷新、被动槽位与 Markdown 降级标志各自受极短锁/原子保护，绝不持锁发起任何 HTTP 或 WS 网络 I/O。
- **失败与取消边界**：外部 API 错误统一收口为脱敏 `ErrUpstream(channel_error)`；长轮询与 WS 连接遇瞬态网络错误或 429 自动退避重连；收到停机 `ctx.Done()` 时立即中断在途轮询请求、发送 WS 关闭帧并干净退出。

## 6. 代码落点

- 根路径：`backend/internal/channel/`（含 `telegram/`、`qq/` 与 `console/`，具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（纯标准库 `net/http` 实现 Telegram Long Polling）**：零公网 IP / Webhook 配置成本，直接复用系统全局 `proxy` 传输，且不向 `go.mod` 引入任何第三方 Telegram SDK 依赖。
- **取舍 2（Telegram `editMessageText` 流式覆盖私聊与群聊）**：Telegram 原生支持在群内编辑机器人自己发出的消息，群聊多进程协作同样获得实时打字机反馈且不增加额外气泡噪音。
- **取舍 3（QQ 保持精简单机器人实现）**：与“1 进程 = 1 Agent = 每渠道 1 Bot”严格对齐，保留全部已验证的生产级自愈与降级护栏（ACK 看门狗、`markdown: auto`、1800 字符流式、4m30s 被动过期回退）。
