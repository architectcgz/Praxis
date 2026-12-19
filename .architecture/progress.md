---
id: progress
layer: progress
access: writable-by-agent
rule: 仅在需求开始、受阻或全部验收标准达成时更新对应 REQ 行；禁止新增非 REQ 条目、细碎代码变更或过程日记。
---

# Praxis 需求完成度

- **总进度**：`0 / 22`
- **状态说明**：`[TODO]` 未开始 | `[IN_PROGRESS]` 开发中 | `[DONE]` 全部验收达标 | `[BLOCKED]` 受阻

## 消息渠道与聊天交互（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-CHAN-01` | 多通道抽象、QQ 私聊与多机器人群聊接入 | `[TODO]` | `design-channel`, `design-daemon`, `design-config`, `design-storage` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-CHAN-02` | 流式回复、多机器人自然交付与消息聚合 | `[TODO]` | `design-channel`, `design-daemon`, `design-engine` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-CHAN-03` | 快捷斜杠控制与聊天内显式审批交互 | `[TODO]` | `design-daemon`, `design-engine`, `design-approval`, `design-config` | - | 目标架构已定稿，待按新架构实现与验收 |

## 人设与长期记忆（0 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-MEM-01` | 多 Agent 人设定制与严格隔离的分层长期记忆 | `[TODO]` | `design-memory`, `design-config`, `design-context`, `design-engine`, `design-tools` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-MEM-02` | 可精细维护与中文友好的本地笔记检索 | `[TODO]` | `design-memory`, `design-tools`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |

## 主动触达与定时任务（0 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-PROACT-01` | 隔离执行的持久化定时提醒与周期任务 | `[TODO]` | `design-proactive`, `design-engine`, `design-storage`, `design-tools`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-PROACT-02` | 默认开启且遵守免打扰与双冷却的适度主动关怀 | `[TODO]` | `design-proactive`, `design-engine`, `design-storage`, `design-memory`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |

## 对话执行与长对话管理（0 / 4）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-EXEC-01` | 多房间隔离与单房间严格有序执行 | `[TODO]` | `contract-events`, `contract-error-protocol`, `contract-validation`, `design-engine`, `design-daemon`, `design-storage` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-EXEC-02` | 透明的实时执行进展与清晰终态反馈 | `[TODO]` | `contract-error-protocol`, `contract-events`, `design-core`, `design-platform`, `design-provider`, `design-modelcall`, `design-engine`, `design-daemon`, `design-channel` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-EXEC-03` | 随时中止任务与主人优先抢占 | `[TODO]` | `contract-events`, `design-engine`, `design-daemon`, `design-approval` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-EXEC-04` | 长对话自动压缩延续与超限保护 | `[TODO]` | `design-context`, `design-memory`, `design-engine`, `design-storage`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |

## 模型接入与配置管理（0 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-MODEL-01` | 可读单主配置、密钥分离与热重载 | `[TODO]` | `contract-error-protocol`, `contract-validation`, `design-config`, `design-bootstrap`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-MODEL-02` | 官方与第三方中转/国产模型兼容及运行时选用 | `[TODO]` | `design-core`, `design-config`, `design-provider`, `design-modelcall`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |

## 工具能力、技能与安全控制（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-TOOL-01` | 精简内置工具、渐进式 `SKILL` 与 7x24 弹性 `MCP` | `[TODO]` | `contract-error-protocol`, `contract-validation`, `design-platform`, `design-toolcore`, `design-tools`, `design-skill`, `design-mcp`, `design-toolexec`, `design-bootstrap` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-TOOL-02` | 按 Agent 最小权限绑定与敏感路径隔离 | `[TODO]` | `contract-validation`, `design-toolcore`, `design-tools`, `design-skill`, `design-mcp`, `design-toolexec` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-TOOL-03` | 分级审批、本地安全白名单与防死锁超时保护 | `[TODO]` | `contract-events`, `design-approval`, `design-toolexec`, `design-engine`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |

## 多 Agent 协作（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-COLLAB-01` | 多 Agent 群聊房间与分视角共享上下文 | `[TODO]` | `design-engine`, `design-context`, `design-channel`, `design-memory`, `design-config` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-COLLAB-02` | 自然轮流发言、自主接力与防循环护栏 | `[TODO]` | `design-engine`, `design-daemon`, `design-channel` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-COLLAB-03` | 私聊轻量同步只读专项咨询（`ask_agent`） | `[TODO]` | `design-engine`, `design-tools`, `design-toolcore`, `contract-history-jsonl` | - | 目标架构已定稿，待按新架构实现与验收 |

## 历史轨迹、恢复与可观测性（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-HIST-01` | 可读可分析的本地对话与任务轨迹存储 | `[TODO]` | `contract-history-jsonl`, `design-storage`, `design-engine`, `design-core` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-HIST-02` | 异常退出安全恢复与平滑向前兼容 | `[TODO]` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation`, `design-storage`, `design-engine`, `design-bootstrap` | - | 目标架构已定稿，待按新架构实现与验收 |
| `REQ-HIST-03` | 全量准确的用量、缓存与耗时可观测统计 | `[TODO]` | `contract-history-jsonl`, `design-core`, `design-storage`, `design-engine`, `design-modelcall`, `design-daemon` | - | 目标架构已定稿，待按新架构实现与验收 |
