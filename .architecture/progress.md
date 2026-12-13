---
id: progress
layer: progress
access: writable-by-agent
rule: 仅在需求开始、受阻或全部验收标准达成时更新对应 REQ 行；禁止新增非 REQ 条目、细碎代码变更或过程日记。
---

# Praxis 需求完成度

- **总进度**：`0 / 21`
- **状态说明**：`[TODO]` 未开始 | `[IN_PROGRESS]` 开发中 | `[DONE]` 全部验收达标 | `[BLOCKED]` 受阻

## 工作区与会话管理（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-WS-01` | 本地项目注册与管理 | `[IN_PROGRESS]` | `contract-validation`, `design-core`, `design-platform`, `design-project`, `design-storage`, `design-sdk`, `design-wails`, `design-frontend-workspace` | - | - |
| `REQ-WS-02` | 任务会话的创建、检索与整理 | `[IN_PROGRESS]` | `contract-validation`, `design-core`, `design-storage`, `design-project`, `design-naming`, `design-hook`, `contract-events`, `design-config`, `design-session`, `design-sdk`, `design-wails`, `design-frontend-session`, `design-frontend-workspace` | - | - |
| `REQ-WS-03` | 多会话页签并行与安全关闭 | `[IN_PROGRESS]` | `design-system`, `design-project`, `contract-events`, `design-session`, `design-run`, `design-bootstrap`, `design-sdk`, `design-wails`, `design-frontend-session`, `design-frontend-workspace` | - | - |

## 主任务执行与长对话（0 / 4）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-EXEC-01` | 单会话独占主任务与忙时反馈 | `[IN_PROGRESS]` | `contract-events`, `contract-error-protocol`, `contract-validation`, `design-project`, `design-hook`, `design-session`, `design-run`, `design-run-loop`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-EXEC-02` | 透明的实时执行过程与终态反馈 | `[IN_PROGRESS]` | `contract-error-protocol`, `contract-events`, `design-core`, `design-platform`, `design-hook`, `design-provider`, `design-modelcall`, `design-session`, `design-run`, `design-run-loop`, `design-sdk`, `design-wails`, `design-frontend-foundation`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-EXEC-03` | 随时中止主任务 | `[IN_PROGRESS]` | `contract-events`, `design-run`, `design-run-loop`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-EXEC-04` | 长对话自动延续与超限保护 | `[IN_PROGRESS]` | `design-context`, `design-run`, `design-run-loop`, `design-sdk`, `design-frontend-agent` | - | - |

## 模型接入与配置管理（0 / 2）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-MODEL-01` | 本地文件配置与开箱引导 | `[IN_PROGRESS]` | `contract-error-protocol`, `contract-validation`, `design-config`, `design-naming`, `design-bootstrap`, `design-sdk`, `design-wails`, `design-frontend-foundation`, `design-frontend-workspace` | - | - |
| `REQ-MODEL-02` | 按会话独立选用模型与推理深度 | `[IN_PROGRESS]` | `design-core`, `design-config`, `design-provider`, `design-modelcall`, `design-sdk`, `design-wails`, `design-frontend-foundation`, `design-frontend-agent` | - | - |

## 本地工具与安全控制（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-TOOL-01` | 项目范围内的文件读写与本地命令能力 | `[IN_PROGRESS]` | `contract-error-protocol`, `contract-validation`, `design-platform`, `design-hook`, `design-tools`, `design-toolexecution`, `design-bootstrap`, `design-sdk`, `design-wails`, `design-frontend-foundation`, `design-frontend-agent` | - | - |
| `REQ-TOOL-02` | 工具启停开关与最小暴露 | `[IN_PROGRESS]` | `contract-validation`, `design-config`, `design-tools`, `design-toolexecution`, `design-bootstrap`, `design-sdk` | - | - |
| `REQ-TOOL-03` | 分级审批策略与知情确认 | `[IN_PROGRESS]` | `contract-events`, `design-approval`, `design-toolexecution`, `design-session`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |

## 主子代理协作（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-COLLAB-01` | 委派最小权限的独立子代理 | `[IN_PROGRESS]` | `design-tools`, `design-run`, `design-sdk`, `design-frontend-agent` | - | - |
| `REQ-COLLAB-02` | 子代理过程可控、可观测与结果回流 | `[IN_PROGRESS]` | `contract-events`, `design-tools`, `design-run`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-COLLAB-03` | 主子任务严格同生共死 | `[IN_PROGRESS]` | `design-system`, `design-run`, `design-bootstrap`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |

## 历史回顾与恢复（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-HIST-01` | 主、子代理历史完整可回溯与流畅翻阅 | `[IN_PROGRESS]` | `contract-history-jsonl`, `contract-events`, `design-core`, `design-storage`, `design-session`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-HIST-02` | 异常退出安全恢复与损坏数据保护 | `[IN_PROGRESS]` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation`, `design-core`, `design-storage`, `design-bootstrap`, `design-session`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |
| `REQ-HIST-03` | 全量准确的消耗统计与未知值区分 | `[IN_PROGRESS]` | `contract-history-jsonl`, `design-core`, `design-storage`, `design-session`, `design-sdk`, `design-frontend-session`, `design-frontend-agent` | - | - |

## 桌面交互与体验（0 / 3）

| REQ ID | 需求名称 | 状态 | 关联设计 | 完成日期 | 阻塞 / 说明 |
| --- | --- | --- | --- | --- | --- |
| `REQ-UI-01` | 桌面窗口适配、键盘操作与焦点隔离 | `[IN_PROGRESS]` | `design-wails`, `design-frontend-foundation`, `design-frontend-workspace`, `design-frontend-agent` | - | - |
| `REQ-UI-02` | 主题切换、减少动效与精简界面 | `[IN_PROGRESS]` | `design-frontend-foundation`, `design-frontend-workspace` | - | - |
| `REQ-UI-03` | 可行动的错误反馈与异步状态区分 | `[IN_PROGRESS]` | `contract-error-protocol`, `design-core`, `design-platform`, `design-wails`, `design-frontend-foundation`, `design-frontend-workspace`, `design-frontend-session`, `design-frontend-agent` | - | - |
