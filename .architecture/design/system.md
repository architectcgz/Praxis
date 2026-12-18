---
id: design-system
layer: system
access: read-only
depends: []
read_when: 进入模块设计或开发前，确认系统分层、应用入口、主链路、运行实体所有权及退出顺序。
---

# Praxis 系统总体架构

## 1. 分层与模块依赖图

箭头表示调用方依赖被调用方。通道层与主动触达引擎均通过统一入口与常驻守护层协作，不反向耦合底层执行细节。

```text
backend/main.go (CLI / 信号与单实例守护)
       |
       +-> internal/channel (统一 Channel 接口 + 流式节流器)
       |        +-> internal/channel/qq      (QQ 官方 WS 长连接 + C2C stream_messages + 主动单聊)
       |        +-> internal/channel/console (本地终端交互调试通道)
       |
       +-> internal/daemon (主人认证 / 连发合并 / 队列 / 指令与审批路由 / 实时事件桥接)
                |
                +-> internal/bootstrap (启动装配、默认文件初始化、工具注册与资源关闭)
                +-> internal/proactive (SQLite 定时调度 + 免打扰主动关怀心跳)
                +-> internal/memory    (profile.md 长期档案 + Markdown 笔记与检索)
                +-> internal/core/session -> internal/storage/history
                +-> internal/core/run -----> internal/core/session
                         +-> run/{approval,toolexecution,hook}
                         +-> config / context / modelcall / tools

底层能力：provider / tools / config / storage/{sqlite,history} / platform
公开共享模型：backend/core（仅标准库）
```

## 2. 依赖与数据边界

- `internal/channel` 定义与平台无关的最小收发与流式回复接口；具体平台适配器（如 `channel/qq`）只依赖 `internal/channel` 与标准库/网络库，严禁直接依赖会话、数据库或 Run 编排。
- `internal/daemon` 是常驻进程的唯一业务编排入口，负责单主人安全白名单、一次性配对码绑定、控制指令与审批快路径、短消息防抖聚合、忙态队列以及将 `core.Event` 投影为通道流式回复与审批提示。
- `internal/memory` 独占 `~/.praxis/memory/` 下的 Markdown 记忆文件读写与检索；每次主 Run 前通过动态提示词装配注入核心档案、当前时间与活跃工作目录，不改动历史 JSONL 格式。
- `internal/proactive` 依赖 `storage/sqlite` 持久化定时任务，通过最小回调接口向 `daemon` 发起定时任务执行或主动关怀推送，不直接操作通道或会话内部锁。
- `storage/sqlite`（`~/.praxis/praxis.db`）保存主会话元数据、定时任务表与守护状态键值；`storage/history` 保存每个 Agent 的追加式 JSONL 历史与累计统计。
- 所有外层入口一次校验，内部直接消费可信数据；遵循 `contract-error-protocol`、`contract-validation`、`contract-events` 和 `contract-history-jsonl`。

## 3. 端到端主链路

1. **启动与单实例守护**：获取用户级单实例文件锁，由 `bootstrap.Assemble` 初始化数据目录、日志、默认配置/人设、SQLite、历史存储、记忆存储、工具注册表与核心 Coordinator；打开或新建活跃主对话，启动定时调度器、主动关怀心跳及选定消息通道。
2. **主人入站与执行**：通道收到消息后交 `daemon` 校验主人身份（未绑定时走一次性 `/bind <配对码>`）；快捷指令与待审批确认走快路径立即执行；普通文本经短防抖合并后排队提交至 `Coordinator.StartMainRun`。
3. **流式回复与审批闭环**：`daemon` 订阅当次 Run 的 `core.Event`：`text_delta` 经通用节流器驱动通道 `StreamWriter`（QQ 走 `stream_messages`，失败自动降级 `messages`）；`tool_approval_required` 立即推送命令/参数预览等待主人回复裁决；终态事件闭合流并自动排空后续排队消息。
4. **定时与主动关怀**：调度器按 `next_run_at` 休眠唤醒，原子推进下次触发时间后委派 `daemon` 运行定时提示并主动推送结果；关怀心跳在非免打扰时段且满足静默间隔与日上限时发起单次判定调用，返回静默标记则不打扰且不污染历史，否则主动推送并写入主对话历史。
5. **优雅退出**：收到 `SIGINT`/`SIGTERM` 后，依次停止通道接收入站、关闭调度与心跳、排空队列并由 `Coordinator.Shutdown` 在共享预算内停运主子任务、关闭会话日志、关闭数据库与日志句柄并释放单实例锁。

## 4. 全局所有权与并发总则

| 所有者 | 持有及保护范围 | 结束条件 |
| --- | --- | --- |
| `daemon.Service` | 活跃主会话引用、主人绑定状态、入站防抖器、忙态队列、当次流式回复与待审批索引 | 进程退出 |
| `session.Session` | 会话四态、可变工作目录 `workDir`、审批覆盖、主子名册与历史日志句柄 | 切新会话或退出 |
| `run.Coordinator` | 主任务槽、任务取消与停运；主 Run 拥有 `SubagentGroup` | 终态结算或退出 |
| `proactive.Engine` | 定时唤醒循环、主动关怀心跳循环与日发送计数边界 | 进程退出 |
| `channel.Channel` | 平台长连接、Token 缓存、消息去重与单通道出站流 | 进程退出 |

- 启动配置冻结共享；各层短锁仅保护内存状态切换，严禁持锁执行网络请求、磁盘 I/O、模型调用或阻塞等待。
- 单个主对话同一时刻至多存在一个活跃主 Run（含定时任务执行与主动压缩），用户与主动引擎共享同一序列化准入边界。
