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
- **杂项与教训**：`misc/`（随手资料）与 `lessons/`（通用复盘）默认不扫描，禁止 Agent 擅自修改（由 Git `pre-commit` 守卫拦截）；当用户明确要求总结或记录 `lessons/` 时，应当遵循全局 `architecture-docs` Skill 规范通过 `scripts/add_lesson.py` 写入（提交时经用户授权使用 `ALLOW_ARCH_EDIT=1` 放行），而不是拒绝修改。
- **渐进加载**：
  - 从需求出发：`INDEX.md` + `progress.md` -> 对应 1 份 `requirements/<domain>.md` -> `design/system.md` + 命中的 `design/<module>/design.md` 及 `depends` 契约 -> 查 `directory.md` 直达代码。
  - 从代码出发：先查 `directory.md` 定位设计模块与 `REQ-xxx`，仅按需读取命中文档。

## 需求地图（`requirements/`）

| 域 | 文件 | REQ 范围 | 摘要 |
| --- | --- | --- | --- |
| 总览 | `requirements/overview.md` | `NFR-01..05` | 产品定位、核心场景、非目标与全局约束 |
| 工作区 | `requirements/workspace.md` | `REQ-WS-01..03` | 本地项目注册管理、会话检索整理、多页签并行与关闭 |
| 主任务执行 | `requirements/execution.md` | `REQ-EXEC-01..04` | 独占主任务、实时过程与终态反馈、中止、长对话延续 |
| 模型配置 | `requirements/models.md` | `REQ-MODEL-01..02` | 文件配置与首启引导、会话模型与推理选择 |
| 工具安全 | `requirements/tools.md` | `REQ-TOOL-01..03` | 项目内工具能力与边界、工具开关、分级审批与知情确认 |
| 主子协作 | `requirements/collaboration.md` | `REQ-COLLAB-01..03` | 最小权限子代理委派、过程可控回流、主子同生共死 |
| 历史恢复 | `requirements/history.md` | `REQ-HIST-01..03` | 主/子历史回看翻阅、异常安全恢复与损坏保护、全量统计 |
| 桌面体验 | `requirements/interaction.md` | `REQ-UI-01..03` | 桌面窄窗与键盘焦点、主题与精简界面、状态区分与报错 |

## 设计地图（`design/`）

| ID | 文件 | 涵盖 REQ | 依赖契约 | 何时读取 |
| --- | --- | --- | --- | --- |
| `design-system` | `design/system.md` | 全局 | - | 确认系统分层、Go SDK 解耦边界、主链路与并发总则 |
| `contract-history-jsonl` | `design/contracts/history-jsonl.md` | `REQ-HIST-01..03` | - | 涉及 Agent 历史格式、分页、冷开探针与崩溃恢复时 |
| `contract-error-protocol` | `design/contracts/error-protocol.md` | `REQ-EXEC-02`, `REQ-MODEL-01`, `REQ-TOOL-01`, `REQ-HIST-02`, `REQ-UI-03` | - | 涉及稳定错误码、`{ code, params? }` 白名单、Wails `ServiceOptions.MarshalError` 与前端穷尽码表时 |
| `contract-events` | `design/contracts/events.md` | `REQ-WS-03`, `REQ-EXEC-02..03`, `REQ-TOOL-03`, `REQ-COLLAB-02`, `REQ-HIST-01` | `contract-history-jsonl`, `contract-error-protocol` | 涉及上游模型 SSE 流事件，或后端向宿主/前端推送的全部 20 种业务事件时 |
| `contract-validation` | `design/contracts/validation.md` | `REQ-WS-01..02`, `REQ-MODEL-01`, `REQ-TOOL-01..02`, `REQ-HIST-02` | `contract-error-protocol` | 涉及入参、配置、存储、模型响应、工具参数或路径安全校验归属时 |
| `design-core` | `design/core/design.md` | `REQ-WS-01..02`, `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01..03`, `REQ-UI-03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 涉及共享领域结构、历史条目内存模型、用量/耗时、事件与错误码时 |
| `design-storage` | `design/storage/design.md` | `REQ-WS-01..02`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `design-core` | 涉及项目文件、SQLite 元数据、JSONL 编解码、恢复与分页时 |
| `design-config` | `design/config/design.md` | `REQ-MODEL-01..02`, `REQ-TOOL-02` | `contract-error-protocol`, `design-core` | 涉及本地配置文件定位、首启默认补齐、按需字段校验与运行常量时 |
| `design-sdk` | `design/sdk/design.md` | `REQ-WS-01..03`, `REQ-EXEC-01..04`, `REQ-MODEL-01..02`, `REQ-TOOL-01..03`, `REQ-COLLAB-01..03`, `REQ-HIST-01..03`, `NFR-02` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation`, `design-core`, `design-storage`, `design-config`, `design-bootstrap`, `design-session`, `design-run` | 涉及纯 Go SDK 公开应用门面、B1 外部入参校验、项目 CRUD 及项目下会话编排、只读模型目录或跨宿主事件订阅时 |
| `design-wails` | `design/wails/design.md` | `REQ-WS-01..03`, `REQ-EXEC-02`, `REQ-MODEL-01..02`, `REQ-TOOL-01`, `REQ-UI-01`, `REQ-UI-03`, `NFR-01..02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-core`, `design-sdk` | 涉及 Wails 3 桌面宿主壳、原生 `SingleInstance`、窗口生命周期与启动容错、`ServiceOptions.MarshalError` 错误编码、静态注册事件投影或原生目录选择/文件定位时 |
| `design-bootstrap` | `design/bootstrap/design.md` | `REQ-WS-03`, `REQ-MODEL-01`, `REQ-TOOL-01..02`, `REQ-COLLAB-03` | `contract-error-protocol`, `design-core`, `design-platform`, `design-config`, `design-storage`, `design-tools`, `design-session`, `design-run` | 涉及应用启动初始化、默认配置补齐接入、内置工具注册、内部依赖装配拓扑或资源收尾关闭时 |
| `design-platform` | `design/platform/design.md` | `REQ-WS-01`, `REQ-EXEC-02`, `REQ-TOOL-01`, `REQ-UI-03`, `NFR-03` | `contract-error-protocol`, `contract-validation`, `design-core` | 涉及内部 ID 生成与资源名安全校验、跨平台路径规范化与符号链接防逃逸（B6）、`praxis.log` 结构化诊断日志或通用单调秒表 `Span` 时 |
| `design-hook` | `design/hook/design.md` | `REQ-EXEC-01..02`, `REQ-TOOL-01` | `contract-error-protocol`, `design-core` | 涉及内核主操作前后 5 组扩展切入点、值传递与白名单改写边界时 |
| `design-provider` | `design/provider/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-core` | 涉及三大模型协议编解码、非流式 `Complete` 与流式 `Stream`、代理 HTTP、SSE 流与上游脱敏时 |
| `design-modelcall` | `design/modelcall/design.md` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-platform`, `design-provider` | 涉及纯净模型请求接口 `Client`（非流式 `Complete` / 流式 `Stream`）、流保序组装、非侵入计时装饰器 `WithTiming` 或通用重试函数 `Retry` 时 |
| `design-tools` | `design/tools/design.md` | `REQ-TOOL-01..02`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation`, `design-core` | 涉及工具接口、注册表、延迟发现加载、内置目录工具、主子协作工具或超长输出转存时 |
| `design-approval` | `design/approval/design.md` | `REQ-TOOL-03` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-provider`, `design-modelcall` | 涉及主代理分级审批、冻结参数人工确认、单次裁决、`OnWaitingChanged` 回调或 `auto` 非流式风险审核降级时 |
| `design-toolexecution` | `design/toolexecution/design.md` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `contract-validation`, `design-tools`, `design-approval`, `design-hook` | 涉及单轮工具批次授权检查、两步参数准备、只读并发/写串行调度、`Authorizer` 或结构化错误回执时 |
| `design-context` | `design/context/design.md` | `REQ-EXEC-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation`, `design-platform`, `design-provider`, `design-hook` | 涉及活跃窗口构建、实测锚点与协议对齐估算、90% 触发压缩至 10%-20% 目标水位或超限保护时 |
| `design-session` | `design/core/session/design.md` | `REQ-WS-02..03`, `REQ-EXEC-01..02`, `REQ-TOOL-03`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation`, `design-storage` | 涉及会话 CRUD、`opening/open/closing` 生命周期状态、历史分页、自动命名、内存审批覆盖或 `Session`/`Agent` 资源容器时 |
| `design-run` | `design/core/run/design.md` | `REQ-WS-03`, `REQ-EXEC-01..04`, `REQ-COLLAB-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation`, `design-session` | 涉及纯运行期调度 `Coordinator`、主/子同构 `Run` 与运行期事件唯一统一收口、模型尝试重试落盘、结算或 `SubagentGroup` 收尾时 |
| `design-run-loop` | `design/core/run/loop.md` | `REQ-EXEC-01..04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `design-run` | 涉及无状态单 Agent ReAct 多轮循环、局部上下文演进、预算压缩触发、直连工具批调度或 `LoopCallback.OnTurnEnded` 时 |
| `design-frontend-foundation` | `design/frontend/foundation/design.md` | `REQ-EXEC-02`, `REQ-MODEL-01..02`, `REQ-TOOL-01`, `REQ-UI-01..03`, `NFR-03`, `NFR-05` | `contract-error-protocol`, `contract-events`, `contract-history-jsonl`, `contract-validation`, `design-wails` | 涉及前端挂载壳、Wails 3 生成绑定错误归约、编译期穷尽错误码表、静态事件按会话路由订阅、焦点隔离 `Overlay`、`AsyncStateView` 或双主题/零 `!important` 样式基座时 |
| `design-frontend-workspace` | `design/frontend/workspace/design.md` | `REQ-WS-01..03`, `REQ-MODEL-01`, `REQ-UI-01..03`, `NFR-05` | `contract-error-protocol`, `contract-validation`, `design-wails`, `design-frontend-foundation`, `design-frontend-session`, `design-frontend-agent` | 涉及工作区精简左导轨、窄窗抽屉、多页签保活、关闭确认与 `closing`/`deleting` 禁点、项目创建/编辑/级联删除、单项目损坏提示或三态主题偏好时 |
| `design-frontend-session` | `design/frontend/session/design.md` | `REQ-WS-02..03`, `REQ-EXEC-01..03`, `REQ-TOOL-03`, `REQ-COLLAB-02..03`, `REQ-HIST-01..03`, `REQ-UI-03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `design-frontend-foundation` | 涉及多会话隔离 `sessionStore`、20 种事件纯归约、即时 `runId`、`offset` 去重绝对排序、`run_exited_uncommitted` 或按 Run 停止控制时 |
| `design-frontend-agent` | `design/frontend/agent/design.md` | `REQ-EXEC-01..04`, `REQ-MODEL-02`, `REQ-TOOL-01`, `REQ-TOOL-03`, `REQ-COLLAB-01..03`, `REQ-HIST-01..03`, `REQ-UI-01`, `REQ-UI-03`, `NFR-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `design-frontend-foundation`, `design-frontend-session` | 涉及 Agent 对话流锚点保活翻页、工具配对/差异/字节单位、主代理冻结审批卡片、纯监控懒加载 `SubagentDeck`、模型/审批选择器或全量未知/零值统计与耗时组件时 |
