---
id: progress
layer: progress
access: writable-by-agent
rule: 仅在需求开始、受阻或全部验收标准达成时更新对应 REQ 行；禁止新增非 REQ 条目、细碎代码变更或过程日记。
---

# Praxis 需求完成度

- **总进度**：`20 / 22`
- **状态说明**：`[TODO]` 未开始 | `[IN_PROGRESS]` 开发中 | `[DONE]` 全部验收达标 | `[BLOCKED]` 受阻

## 消息渠道与聊天交互（1 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-CHAN-01` | 多通道抽象与 QQ 官方单聊接入 | `[IN_PROGRESS]` | `design-channel`, `design-daemon`, `design-config` | - | 代码构建与静态检查通过，待用户填入 QQ 凭据人工实机联调 |
| `REQ-CHAN-02` | 流式回复体验与自然消息聚合 | `[IN_PROGRESS]` | `design-channel`, `design-daemon` | - | 代码构建与静态检查通过，待 QQ 真机单聊流式与降级人工回归 |
| `REQ-CHAN-03` | 快捷控制指令与聊天内审批交互 | `[DONE]` | `design-daemon`, `design-session`, `design-approval` | 2026-12-19 | - |

## 人设与长期记忆（2 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-MEM-01` | 可定制陪伴人设与持久核心档案 | `[DONE]` | `design-memory`, `design-config`, `design-run`, `design-tools` | 2026-12-19 | - |
| `REQ-MEM-02` | 可检索的长期笔记与事实记忆 | `[DONE]` | `design-memory`, `design-tools` | 2026-12-19 | - |

## 主动触达与定时任务（2 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-PROACT-01` | 对话式创建与持久化的定时提醒与周期任务 | `[DONE]` | `design-proactive`, `design-storage`, `design-tools`, `design-daemon` | 2026-12-19 | - |
| `REQ-PROACT-02` | 遵守免打扰时段的适度主动关怀 | `[DONE]` | `design-proactive`, `design-daemon`, `design-memory` | 2026-12-19 | - |

## 主任务执行与长对话（4 / 4）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-EXEC-01` | 单一连续主对话与有序执行 | `[DONE]` | `contract-events`, `design-session`, `design-run`, `design-daemon` | 2026-12-19 | - |
| `REQ-EXEC-02` | 透明的实时执行过程与终态反馈 | `[DONE]` | `contract-events`, `design-run`, `design-daemon`, `design-channel` | 2026-12-19 | - |
| `REQ-EXEC-03` | 随时中止主任务 | `[DONE]` | `contract-events`, `design-run`, `design-daemon` | 2026-12-19 | - |
| `REQ-EXEC-04` | 长对话自动延续与超限保护 | `[DONE]` | `design-context`, `design-run`, `design-daemon` | 2026-12-19 | - |

## 模型配置（2 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-MODEL-01` | 文件配置与首启引导 | `[DONE]` | `design-config`, `design-bootstrap` | 2026-12-19 | - |
| `REQ-MODEL-02` | 运行时模型与推理选择 | `[DONE]` | `design-core`, `design-provider`, `design-modelcall`, `design-daemon` | 2026-12-19 | - |

## 工具安全（3 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-TOOL-01` | 本地文件、命令、联网、记忆与定时工具能力 | `[DONE]` | `design-tools`, `design-toolexecution` | 2026-12-19 | - |
| `REQ-TOOL-02` | 按需暴露与最小权限 | `[DONE]` | `design-tools`, `design-toolexecution` | 2026-12-19 | - |
| `REQ-TOOL-03` | 分级审批与知情确认 | `[DONE]` | `design-approval`, `design-toolexecution`, `design-daemon` | 2026-12-19 | - |

## 主子协作（3 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-COLLAB-01` | 最小权限子代理委派 | `[DONE]` | `design-run`, `design-tools` | 2026-12-19 | - |
| `REQ-COLLAB-02` | 过程可控回流 | `[DONE]` | `design-run`, `design-tools` | 2026-12-19 | - |
| `REQ-COLLAB-03` | 主子同生共死 | `[DONE]` | `design-run`, `design-daemon` | 2026-12-19 | - |

## 历史恢复（3 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-HIST-01` | 主/子历史存储与访问 | `[DONE]` | `design-storage`, `design-session` | 2026-12-19 | - |
| `REQ-HIST-02` | 异常安全恢复与损坏保护 | `[DONE]` | `design-storage`, `design-session` | 2026-12-19 | - |
| `REQ-HIST-03` | 全量用量与耗时统计 | `[DONE]` | `design-core`, `design-storage`, `design-run` | 2026-12-19 | - |
