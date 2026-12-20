---
id: index
layer: index
access: read-only
read_when: 任何任务开始前必读，用于确认文档权限规则并定位需要加载的最少文件。
---

# Praxis 架构文档索引

## 权限与读取协议

- **写权限**：仅 `progress.md`（需求完成度）与 `directory.md`（代码目录结构变动时）允许 Agent 自主更新；其余全部文档为 `read-only`，未经用户明确要求禁止修改。
- **规范变更**：经用户明确要求新增或修订需求域、共享契约或模块设计时，必须遵循全局 `architecture-docs` Skill 规范。
- **代码导航**：查代码目录结构或从代码路径反查所属设计/需求，直接读 `directory.md`。
- **杂项与教训**：`misc/` 与 `lessons/` 默认不扫描，禁止 Agent 擅自修改（由 Git `pre-commit` 守卫拦截）；经用户授权记录教训时须通过 `scripts/add_lesson.py` 写入。
- **渐进加载**：需求出发读 `INDEX.md` + `progress.md` -> 对应 `requirements/<domain>.md` -> `design/system.md` + 命中模块与 `depends` 契约 -> `directory.md`；代码出发先查 `directory.md` 反定位。

## 需求地图（`requirements/`）

| 域 | 文件 | REQ 范围 | 摘要 |
| --- | --- | --- | --- |
| 总览 | `requirements/overview.md` | `NFR-01..05` | 1 进程 1 Agent 7x24 个人 AI 伴侣、多进程 Telegram 群协作、单机器人 QQ 接入与全局约束 |
| 消息渠道 | `requirements/channel.md` | `REQ-CHAN-01..03` | Telegram 长轮询与单机器人 QQ 并发接入、`/bind` 与 `/bindgroup`、双向流式回复与显式审批控制 |
| 人设与记忆 | `requirements/memory.md` | `REQ-MEM-01..02` | Agent 人设、私聊/群聊记忆强隔离、压缩前记忆提炼与中文检索 |
| 主动触达 | `requirements/proactive.md` | `REQ-PROACT-01..02` | 隔离无人值守定时任务与默认开启的双冷却主动关怀心跳 |
| 对话执行 | `requirements/execution.md` | `REQ-EXEC-01..04` | 多房间隔离有序执行、实时进展、`/stop` 抢占与长对话自动压缩 |
| 模型配置 | `requirements/models.md` | `REQ-MODEL-01..02` | `config.yaml` + `secrets.env` 热重载与官方/中转/国产模型兼容 |
| 工具与技能 | `requirements/tools.md` | `REQ-TOOL-01..03` | 精简内置工具、`SKILL.md` 渐进技能、7x24 MCP、路径守卫与超时审批 |
| 多代理协作 | `requirements/collaboration.md` | `REQ-COLLAB-01..03` | 多进程 Telegram 群被动旁听、人类优先防循环护栏、`[PASS]` 静默退出与本地只读咨询 `ask_agent` |
| 轨迹与恢复 | `requirements/history.md` | `REQ-HIST-01..03` | 可分析 `v:2` JSONL 轨迹（含群旁听记录）、崩溃安全恢复、向前兼容与全量统计 |

## 设计地图（`design/`）

| ID | 文件 | 涵盖 REQ | 依赖契约 | 何时读取 |
| --- | --- | --- | --- | --- |
| `design-system` | `design/system.md` | 全局 | - | 确认系统分层 DAG、1 进程 1 Agent 多渠道主链路与全局并发/所有权总则 |
| `contract-error-protocol` | `design/contracts/error-protocol.md` | 全局 | - | 定义、包装、脱敏或透传 8 类 `AppError` 时必读 |
| `contract-events` | `design/contracts/events.md` | `REQ-EXEC-01..03`, `REQ-TOOL-03`, `REQ-COLLAB-01..02` | `contract-error-protocol` | 生产或消费上游模型流事件与 6 种 `core.StreamEvent` 时必读 |
| `contract-history-jsonl` | `design/contracts/history-jsonl.md` | `REQ-HIST-01..03`, `REQ-COLLAB-03` | `contract-error-protocol` | 涉及 `v:2` 可分析 JSONL 轨迹、`group_observe`、`seq` 压缩或崩溃恢复时必读 |
| `contract-validation` | `design/contracts/validation.md` | 全局 | `contract-error-protocol` | 新增 B1..B6 边界校验、路径守卫或 SSRF 防护前必读 |
| `design-core` | `design/core/design.md` | `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01..03` | `contract-error-protocol`, `contract-events`, `contract-history-jsonl` | 修改跨层零依赖共享模型、工具定义、事件、轨迹或错误类型时 |
| `design-platform` | `design/platform/design.md` | `REQ-EXEC-02`, `REQ-TOOL-01`, `NFR-01` | `contract-error-protocol`, `contract-validation`, `design-core` | 修改 UUIDv7、路径防逃逸、单实例锁、脱敏日志或秒表时 |
| `design-config` | `design/config/design.md` | `REQ-MODEL-01..02`, `REQ-CHAN-01`, `REQ-MEM-01` | `contract-error-protocol`, `contract-validation` | 修改 `config.yaml`（`telegram`/`qq`）、`secrets.env`、`AGENT.md` 或快照热重载时 |
| `design-storage` | `design/storage/design.md` | `REQ-HIST-01..03`, `REQ-PROACT-01..02`, `REQ-CHAN-01` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 修改 `v:2` JSONL 轨迹引擎或 `praxis.db` 迁移与表仓储时 |
| `design-memory` | `design/memory/design.md` | `REQ-MEM-01..02` | `contract-error-protocol`, `contract-validation` | 修改 `ScopedView` 隔离、Markdown 读写或纯 Go CJK 检索时 |
| `design-skill` | `design/skill/design.md` | `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation`, `design-core` | 修改 `SKILL.md` 扫描、目录生成、`load_skill` 或路径放行时 |
| `design-toolcore` | `design/toolcore/design.md` | `REQ-TOOL-01..02`, `REQ-COLLAB-03` | `contract-error-protocol`, `contract-validation`, `design-core` | 修改两阶段 `Tool` 协议、注册表、平面 `ToolSet`、`PathGuard` 或溢盘时 |
| `design-tools` | `design/tools/design.md` | `REQ-TOOL-01..02`, `REQ-MEM-01..02`, `REQ-PROACT-01`, `REQ-COLLAB-03` | `contract-error-protocol`, `contract-validation`, `design-toolcore` | 修改文件、纯 Go 搜索、Shell、SSRF 联网、记忆或定时工具时 |
| `design-mcp` | `design/mcp/design.md` | `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation`, `design-toolcore` | 修改 7x24 MCP 守护监督、断线退避重连、热刷新或远端工具适配时 |
| `design-provider` | `design/provider/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-core` | 修改官方/中转/国产模型协议编解码、能力标志或共享代理传输时 |
| `design-modelcall` | `design/modelcall/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02`, `REQ-HIST-03` | `contract-error-protocol`, `contract-events`, `design-provider` | 修改纯净 `Complete`/`Stream` 请求、计时装饰与防重复退避重试时 |
| `design-context` | `design/context/design.md` | `REQ-EXEC-04`, `REQ-COLLAB-01`, `REQ-MEM-01` | `contract-history-jsonl`, `contract-error-protocol`, `design-core`, `design-platform` | 修改 `BuildForAgent` 视角投影、连续 `user` 合并、O(1) 预算、边界压缩或预压缩记忆提炼时 |
| `design-approval` | `design/approval/design.md` | `REQ-TOOL-03`, `REQ-CHAN-03` | `contract-error-protocol`, `contract-events`, `design-modelcall` | 修改本地白名单、5 分钟超时审批门控、提示屏障或 `auto` 风险审核时 |
| `design-toolexec` | `design/toolexec/design.md` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `design-toolcore`, `design-approval` | 修改工具批两阶段准备冻结、审批衔接与只读并行/写串行调度时 |
| `design-engine` | `design/engine/design.md` | `REQ-EXEC-01..04`, `REQ-COLLAB-01..03`, `REQ-PROACT-01..02` | `contract-history-jsonl`, `contract-events`, `contract-error-protocol` | 修改 `Engine`、单协程 `Room`、`ObserveGroupMessage`、`RunLoop`、`JobRunner` 或 `ask_agent` 时 |
| `design-proactive` | `design/proactive/design.md` | `REQ-PROACT-01..02` | `contract-error-protocol`, `contract-validation`, `design-storage` | 修改 5 段 Cron、过期收敛、隔离定时调度或双冷却主动关怀心跳时 |
| `design-humanlike` | `design/humanlike/design.md` | `REQ-CHAN-01..02`, `REQ-MEM-01`, `REQ-PROACT-02` | `contract-error-protocol`, `contract-validation`, `design-config`, `design-platform` | 修改独立拟人陪伴子系统（闲聊多气泡节奏、半衰期情绪状态机、表达学习、主观日记或 `/humanlike`）时 |
| `design-channel` | `design/channel/design.md` | `REQ-CHAN-01..02`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation` | 修改多通道抽象、Telegram 长轮询与流式、单机器人 QQ 通道、流式节流或终端通道时 |
| `design-daemon` | `design/daemon/design.md` | `REQ-CHAN-01..03`, `REQ-EXEC-01..04`, `REQ-PROACT-01..02` | `contract-events`, `contract-error-protocol`, `contract-validation` | 修改分渠道主人配对、`/bindgroup`、群被动旁听与防循环跳数、斜杠控制、审批快路径或 `/reload` 时 |
| `design-bootstrap` | `design/bootstrap/design.md` | `REQ-MODEL-01`, `REQ-TOOL-01`, `REQ-HIST-02` | `contract-error-protocol` | 修改单向无环 DAG 装配、多渠道并发运行、首启初始化、健康诊断与逆序优雅关闭时 |
