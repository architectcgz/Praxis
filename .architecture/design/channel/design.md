---
id: design-channel
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02]
depends: [contract-error-protocol]
read_when: 开发或修改通用消息通道接口、流式节流降级器、QQ 官方机器人适配或本地终端通道时读取。
---

# 消息通道层设计

## 1. 职责与非职责

- **负责**：定义平台无关的消息入站、普通发送、主动推送与流式回复接口；提供通用流式节流与自动降级包装器；实现 QQ 官方机器人（WebSocket 长连接 + 单聊 `stream_messages` + 主动 `messages`）及本地终端 `console` 通道。
- **不负责**：主人身份授权与配对、消息防抖合并、指令解析、对话历史及模型执行（均归 `design-daemon` 与 `design-run`）。

## 2. 对外接口

### 构造与装配依赖

- `qq.New(cfg qq.Config, httpClient *http.Client) *qq.Channel`
  - 注入依赖：`qq.Config`（AppID、AppSecret、流式开关、Markdown 开关与心跳参数）、`*http.Client`（共享代理与超时策略的 HTTP 客户端）
- `console.New(in io.Reader, out io.Writer) *console.Channel`
  - 注入依赖：标准输入与输出流
- `channel.NewThrottledStream(ch Channel, targetID, replyAnchor string, interval time.Duration) *ThrottledStream`
  - 注入依赖：目标 `Channel`、接收方标识、可选被动回复锚点与节流间隔

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Channel` | `Name() string` | 返回通道稳定标识（如 `qq`、`console`） |
| `Channel` | `Run(ctx context.Context, onMessage func(InboundMessage)) error` | 建立并维持入站接收，直至 `ctx` 取消后优雅退出 |
| `Channel` | `Send(ctx context.Context, targetID, text, replyAnchor string) error` | 发送完整消息；`replyAnchor` 为空时走主动推送路径，超长自动分段 |
| `Channel` | `BeginStream(ctx context.Context, targetID, replyAnchor string) (StreamWriter, error)` | 开启单次流式回复句柄；不支持或无锚点时返回缓冲降级实现 |
| `StreamWriter` | `Update(ctx context.Context, fullText string) error` | 以截至当前的全量文本更新同一条流式消息 |
| `StreamWriter` | `Finish(ctx context.Context, finalText string) error` | 写入终稿并闭合流式状态 |
| `ThrottledStream` | `Push(text string)` | 接收增量或当前完整展示文本，按节流周期合并刷出 |
| `ThrottledStream` | `Finish(ctx context.Context, finalText string) error` | 刷新最终文本并闭合；若此前流式失败则自动降级调用 `Channel.Send` |

## 3. 依赖契约

- 消费的下层端口：`net/http`、`github.com/coder/websocket`
- 遵守的共享契约：`contract-error-protocol`

## 4. 核心数据结构与状态不变量

- `InboundMessage`：`Channel`、`MessageID`、`SenderID`、`Text`、`ReceivedAt`、`ReplyAnchor`、`Interactive`。
- QQ `TokenProvider` 缓存 `access_token` 并在到期前 5 分钟单飞刷新；WebSocket 网关维护 `session_id` 与最新 `seq` 支持断线 Resume，并通过固定容量 LRU 集合按 `msg_id` 幂等去重。
- `ThrottledStream` 在任一 `Update` 失败后标记 `degraded = true`，停止后续增量刷写并在 `Finish` 时通过 `Channel.Send` 一次性送达完整终稿，确保消息不丢、不重复刷屏。

## 5. 关键流程与并发/异常边界

- **正常流程**：`Run -> 鉴权换 Token -> /gateway 建 WS -> Hello/Identify/Heartbeat -> 收到 C2C_MESSAGE_CREATE -> 去重 -> onMessage`。
- **并发与锁边界**：`TokenProvider` 短锁保护凭证缓存与单飞刷新；`ThrottledStream` 单锁保护待刷缓冲与降级标志，网络发送在锁外串行执行。
- **失败与取消策略**：WS 断线按指数退避重连，外层 `ctx` 取消立即退出；QQ Markdown 发送遭平台拒绝时自动降级纯文本重试一次；所有错误日志绝不输出 `AppSecret` 或 `access_token`。

## 6. 代码落点

- 根路径：`backend/internal/channel`（具体文件清单见 `.architecture/directory.md`）

## 7. 关键取舍（前提与边界）

- **取舍 1（纯 Go 轻量 QQ 协议实现）**：直接使用现有 `coder/websocket` 与 `net/http` 实现 QQ v2 协议，避免引入庞大第三方 SDK，完全掌控重连、流式降级与零 CGO 单文件体积。
- **取舍 2（通用节流与自动降级内置通道层）**：不同 IM 平台的流式频率限制与报错形态各异，将节流与降级收口在 `ThrottledStream`，使上层守护层与未来飞书/钉钉适配器无需重复造轮子。
