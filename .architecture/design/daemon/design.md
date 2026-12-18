---
id: design-daemon
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-CHAN-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-events, contract-error-protocol, design-channel, design-memory, design-proactive, design-session, design-run]
read_when: 开发或修改常驻守护服务、主人配对认证、消息防抖排队、快捷指令、审批路由或主动关怀执行逻辑时读取。
---

# 常驻守护服务设计

## 1. 职责与非职责

- **负责**：协调消息通道、单主人认证与配对、入站连发防抖与忙态队列、快捷指令与审批快路径、活跃主对话生命周期、`core.Event` 到流式回复的实时投影、定时任务执行以及主动关怀单次静默判定与历史写入。
- **不负责**：底层通道协议细节（归 `design-channel`）、模型调用与 ReAct 循环（归 `design-run`）、定时时间轮（归 `design-proactive`）。

## 2. 对外接口

### 构造与装配依赖

- `daemon.Open(ctx context.Context, opts daemon.Options) (*daemon.Service, error)`
  - 注入依赖：`Channel`（消息通道）、`DataRoot` 可选覆盖、默认配置与运行时装配（内部经 `bootstrap.Assemble` 完成）

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Service` | `Run(ctx context.Context) error` | 启动主动引擎与消息通道，阻塞直至 `ctx` 取消或致命故障返回 |
| `Service` | `Close(ctx context.Context) error` | 在共享退出预算内停止任务、关闭活跃会话并释放全部存储与日志资源 |
| `Service` | `HandleInbound(msg channel.InboundMessage)` | 主人鉴权、快路径指令/审批分发以及普通消息防抖入队 |
| `Service` | `ExecuteScheduled(ctx context.Context, job proactive.Schedule) error` | 在主对话空闲后以定时任务提示词启动一轮主 Run 并将结果主动推送给主人 |
| `Service` | `ExecuteHeartbeat(ctx context.Context) (bool, error)` | 在非忙态下执行轻量关怀判定；非 `[NO_REPLY]` 时主动推送并记入主对话历史 |

## 3. 依赖契约

- 消费的下层端口：`internal/bootstrap`、`internal/channel`、`internal/memory`、`internal/proactive`、`internal/core/session`、`internal/core/run`、`internal/storage/sqlite`
- 遵守的共享契约：`contract-events`、`contract-error-protocol`

## 4. 核心数据结构与状态不变量

- 全局维持唯一活跃主对话 `activeSession`（存于 `daemon_state["active_session_id"]`，缺失时自动创建），支持 `/new` 原子切换新会话段，旧历史保留在磁盘上。
- `ownerID` 来源优先级：配置文件显式 `channels.qq.ownerOpenId` > `daemon_state["owner_openid"]` > 首启随机 6 位一次性配对码（发送 `/bind <码>` 写入 SQLite 后立即失效）。
- 待审批索引 `pendingApproval` 记录当前等待人工裁决的 `(runID, callID)`；收到审批确认词立即调用 `Coordinator.ResolveApproval`，不进入防抖或排队。

## 5. 关键流程与并发/异常边界

- **正常流程**：`InboundMessage -> 主人核验 -> 快路径(审批/斜杠指令) 或 防抖聚合 -> 串行工作队列 -> Coordinator.StartMainRun -> 消费 Event 驱动 ThrottledStream -> 终态闭合`。
- **并发与锁边界**：`Service.mu` 仅保护活跃会话指针、当前模型选择、主人绑定状态、防抖缓冲区与待处理队列；所有模型运行、通道网络调用和磁盘写盘均在锁外执行，并通过单一执行队列保证同一时刻至多一个主任务或主动任务运行。
- **失败与取消策略**：配置缺少可用模型时仍允许启动并通过快捷提示引导配置；通道断线重连不影响进程存活；退出时先取消通道与主动引擎，再等待 Coordinator 排空并释放所有资源。

## 6. 代码落点

- 根路径：`backend/internal/daemon`（具体文件清单见 `.architecture/directory.md`）

## 7. 关键取舍（前提与边界）

- **取舍 1（主动关怀先轻判定再写历史）**：心跳检查先用单次非流式模型调用判定是否需要开口，返回 `[NO_REPLY]` 直接丢弃不落盘，避免无意义静默记录膨胀主对话上下文；决定开口时才将回复追加至主对话历史确保主人回复时无缝衔接。
- **取舍 2（一次性配对码免手查 OpenID）**：QQ 官方用户的 `user_openid` 无法在首次收消息前从后台查到，引入启动日志一次性配对码使个人部署零门槛，同时严格守住单主人安全红线。
