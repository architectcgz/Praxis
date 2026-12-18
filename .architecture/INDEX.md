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
- **杂项与教训**：`misc/`（随手资料）与 `lessons/`（通用复盘）默认不扫描，禁止 Agent 擅自修改（由 Git `pre-commit` 守卫拦截）；经用户授权记录教训时须通过 `scripts/add_lesson.py` 写入。
- **渐进加载**：
  - 从需求出发：`INDEX.md` + `progress.md` -> 对应 1 份 `requirements/<domain>.md` -> `design/system.md` + 命中的 `design/<module>/design.md` 及 `depends` 契约 -> 查 `directory.md` 直达代码。
  - 从代码出发：先查 `directory.md` 定位设计模块与 `REQ-xxx`，仅按需读取命中文档。

## 需求地图（`requirements/`）

| 域 | 文件 | REQ 范围 | 摘要 |
| --- | --- | --- | --- |
| 总览 | `requirements/overview.md` | `NFR-01..05` | 常驻个人 AI 伴侣与工作助手愿景、核心场景、非目标与全局约束 |
| 消息渠道 | `requirements/channel.md` | `REQ-CHAN-01..03` | 多通道抽象与 QQ 官方单聊、流式回复与消息聚合、指令与审批交互 |
| 人设与记忆 | `requirements/memory.md` | `REQ-MEM-01..02` | 可定制陪伴人设、长期个人档案与可检索本地笔记 |
| 主动触达 | `requirements/proactive.md` | `REQ-PROACT-01..02` | 对话式定时提醒/周期任务与遵守免打扰时段的适度主动关怀 |
| 主任务执行 | `requirements/execution.md` | `REQ-EXEC-01..04` | 连续主对话与有序执行、实时反馈、随时停止与长对话压缩延续 |
| 模型配置 | `requirements/models.md` | `REQ-MODEL-01..02` | 文件配置与首启引导、运行时模型与推理等级选择 |
| 工具安全 | `requirements/tools.md` | `REQ-TOOL-01..03` | 本地文件/命令/联网/记忆/定时工具、按需暴露与分级审批确认 |
| 主子协作 | `requirements/collaboration.md` | `REQ-COLLAB-01..03` | 最小只读权限子代理委派、过程可控回流、主子同生共死 |
| 历史恢复 | `requirements/history.md` | `REQ-HIST-01..03` | 主/子历史记录与回看、异常安全恢复与损坏保护、全量统计 |

## 设计地图（`design/`）

| ID | 文件 | 涵盖 REQ | 依赖契约 | 何时读取 |
| --- | --- | --- | --- | --- |
| `design-system` | `design/system.md` | 全局 | - | 确认系统分层、通道解耦、主链路与并发总则 |
| `contract-history-jsonl` | `design/contracts/history-jsonl.md` | `REQ-HIST-01..03` | - | 涉及 Agent 历史格式、分页、冷开探针与崩溃恢复时 |
| `contract-error-protocol` | `design/contracts/error-protocol.md` | 全局 | - | 任意定义、包装、传播、落盘或脱敏错误码时必读 |
| `contract-events` | `design/contracts/events.md` | `REQ-EXEC-01..03`, `REQ-TOOL-03`, `REQ-COLLAB-02`, `REQ-HIST-01` | `contract-history-jsonl`, `contract-error-protocol` | 生产或消费上游模型流事件与核心业务事件时必读 |
| `contract-validation` | `design/contracts/validation.md` | 全局 | `contract-error-protocol` | 新增入口、配置、持久化或工具参数校验前必读 |
| `design-core` | `design/core/design.md` | `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 修改跨层共享领域模型、历史条目、统计、事件或错误码时 |
| `design-channel` | `design/channel/design.md` | `REQ-CHAN-01..02` | `contract-error-protocol` | 修改通用通道接口、流式节流降级器、QQ 官方机器人或终端通道时 |
| `design-memory` | `design/memory/design.md` | `REQ-MEM-01..02` | `contract-error-protocol`, `contract-validation` | 修改 `profile.md` 长期档案、命名笔记或检索逻辑时 |
| `design-proactive` | `design/proactive/design.md` | `REQ-PROACT-01..02` | `contract-error-protocol`, `contract-validation` | 修改定时任务调度器、Cron 解析、免打扰或主动关怀心跳时 |
| `design-daemon` | `design/daemon/design.md` | `REQ-CHAN-01..03`, `REQ-EXEC-01..04`, `REQ-PROACT-01..02` | `contract-events`, `contract-error-protocol` | 修改常驻守护编排、主人配对、防抖排队、指令与审批路由时 |
| `design-storage` | `design/storage/design.md` | `REQ-HIST-01..03`, `REQ-PROACT-01` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 修改 SQLite 会话/定时/状态仓储或 JSONL 历史存储时 |
| `design-config` | `design/config/design.md` | `REQ-MODEL-01..02`, `REQ-CHAN-01`, `REQ-PROACT-02` | `contract-error-protocol`, `contract-validation` | 修改本地数据目录、默认初始化或模型/渠道/主动设置加载时 |
| `design-bootstrap` | `design/bootstrap/design.md` | `REQ-MODEL-01`, `REQ-TOOL-01..02`, `REQ-HIST-02` | `contract-error-protocol` | 修改启动装配、默认配置补齐、内置工具注册或资源收尾时 |
| `design-platform` | `design/platform/design.md` | `REQ-EXEC-02`, `REQ-TOOL-01`, `NFR-01` | `contract-error-protocol`, `contract-validation`, `design-core` | 修改 ID 生成、路径规范化、单实例锁、诊断日志或单调秒表时 |
| `design-hook` | `design/hook/design.md` | `REQ-EXEC-01..02`, `REQ-TOOL-01` | `contract-error-protocol` | 修改只读输入检查、Run/模型/工具/压缩扩展钩子时 |
| `design-provider` | `design/provider/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-core` | 修改三大模型协议编解码、HTTP 客户端或 SSE 流解码时 |
| `design-modelcall` | `design/modelcall/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-platform`, `design-provider` | 修改纯净模型调用接口、流保序组装、计时装饰器或重试时 |
| `design-tools` | `design/tools/design.md` | `REQ-TOOL-01..02`, `REQ-MEM-01..02`, `REQ-PROACT-01`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation`, `design-core` | 修改工具接口、注册表、文件/终端/联网/记忆/定时/子代理工具时 |
| `design-approval` | `design/approval/design.md` | `REQ-TOOL-03`, `REQ-CHAN-03` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-provider`, `design-modelcall` | 修改主代理分级审批、人工确认或 `auto` 风险审核降级时 |
| `design-toolexecution` | `design/toolexecution/design.md` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-tools`, `design-approval`, `design-hook` | 修改工具批授权检查、两步参数准备与读写并发调度时 |
| `design-context` | `design/context/design.md` | `REQ-EXEC-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation`, `design-platform`, `design-provider`, `design-hook` | 修改活跃窗口构建、预算估算与 90% 触发自动压缩时 |
| `design-session` | `design/core/session/design.md` | `REQ-EXEC-01..02`, `REQ-TOOL-03`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation` | 修改会话生命周期、可变工作目录、冷开恢复、名册与历史访问时 |
| `design-run` | `design/core/run/design.md` | `REQ-EXEC-01..04`, `REQ-COLLAB-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation` | 修改 Coordinator、主/子 Run 执行、动态提示词注入与终态结算时 |
| `design-run-loop` | `design/core/run/loop.md` | `REQ-EXEC-01..04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `design-run` | 修改单 Agent ReAct 多轮循环、压缩触发与工具批调度时 |
