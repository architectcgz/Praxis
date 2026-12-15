---
id: directory
layer: directory
access: writable-by-agent
rule: 描述最终理想目标态的完整代码目录架构；仅在目录、模块或核心文件设计或实现结构变化时同步维护（仅跳过构建产物、依赖缓存与自动生成物），不写代码行号与函数级细节。
read_when: 从目标代码路径反查所属设计与需求，或从需求/设计精确直达目标源码位置时读取。
---

# Praxis 目标代码目录架构

## 1. 代码 <-> 设计 <-> 需求总映射

| 代码路径 | 所属模块设计 | 关联需求（REQ） | 依赖契约 | 职责 |
| --- | --- | --- | --- | --- |
| `backend/main.go` | `design-wails` | `REQ-WS-03`, `NFR-01` | - | 桌面程序入口与 Wails 3 启动（启用原生 `SingleInstance` 单实例保护） |
| `backend/core/` | `design-core` | `REQ-WS-01..02`, `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01..03`, `REQ-UI-03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 跨层共用的纯数据结构（项目、会话、Agent、模型/用量/耗时、历史记录、事件与错误码；全普通 `string` ID，零内部依赖） |
| `backend/sdk/` | `design-sdk` | `REQ-WS-01..03`, `REQ-EXEC-01..04`, `REQ-MODEL-01..02`, `REQ-TOOL-01..03`, `REQ-COLLAB-01..03`, `REQ-HIST-01..03`, `NFR-02` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation` | 应用准入、项目注册表、元数据与会话编排、任务提交、事件订阅及退出排空 |
| `backend/wails/`, `backend/wails/bindings/` | `design-wails` | `REQ-WS-01..03`, `REQ-EXEC-02`, `REQ-MODEL-01..02`, `REQ-TOOL-01`, `REQ-UI-01`, `REQ-UI-03`, `NFR-01..02` | `contract-error-protocol`, `contract-events`, `contract-validation` | 极薄 Wails 3 桌面宿主壳（仅消费 `backend/sdk/` 与 `backend/core/`）、原生 `SingleInstance`、启动容错、系统目录/文件定位、`ServiceOptions.MarshalError` 错误编码与静态注册事件投影（不重复校验入参） |
| `backend/internal/bootstrap/` | `design-bootstrap` | `REQ-WS-03`, `REQ-MODEL-01`, `REQ-TOOL-01..02`, `REQ-COLLAB-03`, `REQ-HIST-02` | `contract-error-protocol` | 内部依赖装配、首启初始化、内置工具注册、失败逆序清理与资源收尾关闭 |
| `backend/internal/platform/` | `design-platform` | `REQ-WS-01`, `REQ-EXEC-02`, `REQ-TOOL-01`, `REQ-UI-03`, `NFR-03` | `contract-error-protocol`, `contract-validation` | 内部 ID 生成（UUIDv7/前缀/资源名校验）、跨平台路径规范化与内部目录隔离（B6）、`praxis.log` 脱敏诊断日志与通用单调秒表 `Span` |
| `backend/internal/config/` | `design-config` | `REQ-WS-02`, `REQ-MODEL-01..02` | `contract-error-protocol`, `contract-validation` | `.praxis/config/` 定位、首启默认配置与 `primary`/`delegate` 补齐、启动一次性按需字段校验与加载不可变 `*Config` |
| `backend/internal/storage/sqlite/`, `backend/internal/storage/history/` | `design-storage` | `REQ-WS-01..02`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 统一项目和会话元数据、独立 Agent 历史的延迟创建、分页与物理恢复 |
| `backend/internal/core/project/` | `design-project` | `REQ-WS-01..03`, `REQ-EXEC-01` | `contract-validation`, `contract-error-protocol` | 共享项目状态、归属会话注册及按实例注销 |
| `backend/internal/core/session/` | `design-session` | `REQ-WS-02..03`, `REQ-EXEC-01..02`, `REQ-TOOL-03`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation` | 打开、关闭与删除排空、Agent 名册与审批、冷恢复及历史读写 |
| `backend/internal/core/naming/` | `design-naming` | `REQ-WS-02`, `REQ-MODEL-01` | `contract-events`, `contract-error-protocol`, `contract-validation` | 内置输入及运行后观察，普通标题和智能优化，后台任务回收 |
| `backend/internal/core/run/` | `design-run`, `design-run-loop` | `REQ-WS-03`, `REQ-EXEC-01..04`, `REQ-COLLAB-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events`, `contract-validation` | Coordinator 独占提交与运行，Run 组织执行和结算，Loop 驱动推理，SubagentGroup 等待子任务退出 |
| `backend/internal/core/run/approval/` | `design-approval` | `REQ-TOOL-03` | `contract-error-protocol`, `contract-events`, `contract-validation` | 仅主代理的冻结参数人工审批挂起队列（构造期注入 `Emitter` 按 `Request.Source` 投递审批事件、经 `OnWaitingChanged` 切状态、返回互斥 `Outcome` 枚举）与 `auto` 模式非流式风险审核（异常保守降级转人工、明细入 `praxis.log`、用量入 Run 统计） |
| `backend/internal/core/run/toolexecution/` | `design-toolexecution` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `contract-validation` | 不可用项即时回执、两步参数准备、只读并发/写串行调度、结构化错误码回执（构造期注入 `Emitter`，批次载体 `toolBatch` 按 `Source` 投递工具进度事件） |
| `backend/internal/core/run/hook/` | `design-hook` | `REQ-WS-02`, `REQ-EXEC-01..02`, `REQ-TOOL-01` | `contract-error-protocol`, `contract-validation` | 只读输入检查、专用拒绝值、输入提交后与运行结束观察、模型及工具扩展分发 |
| `backend/internal/context/` | `design-context` | `REQ-EXEC-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 活跃窗口模型上下文构建、实测锚点与协议对齐预算估算及 90%->10%-20% 基于 `offset` 的摘要压缩 |
| `backend/internal/modelcall/` | `design-modelcall` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation` | 纯净抽象模型请求接口 `Client`（非流式 `Complete` / 流式 `Stream`、保序组装）、非侵入计时装饰器 `WithTiming` 与通用阶梯退避重试函数 `Retry`（零 `Emitter`/Hook/存储依赖，供 `run` 及任意未来模块共用） |
| `backend/internal/provider/`, `backend/internal/provider/router/`, `backend/internal/provider/httpclient/`, `backend/internal/provider/streaming/`, `backend/internal/provider/openai_chat/`, `backend/internal/provider/openai_responses/`, `backend/internal/provider/anthropic/` | `design-provider` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation` | 三大协议路由、非流式 `Complete` 与流式 `Stream`、代理 HTTP 客户端与严格上游脱敏、SSE 流解析、协议编解码与可重试标注 |
| `backend/internal/tools/` | `design-tools` | `REQ-TOOL-01..02`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation` | 工具注册表、授权工具集与延迟发现加载（`list_tools`/`load_tools`）、内置目录与终端工具（`read_file`/`search_files`/`apply_patch`/`bash`/`powershell`）、动词开头主子协作工具与长输出转存 |
| `frontend/src/app/` | `design-frontend-foundation` | `REQ-UI-01..03`, `NFR-05` | - | 前端根应用组合外壳与顶层渲染错误边界 |
| `frontend/src/api/` | `design-frontend-foundation` | `REQ-EXEC-02`, `REQ-MODEL-01..02`, `REQ-TOOL-01`, `REQ-UI-03`, `NFR-03` | `contract-error-protocol`, `contract-events`, `contract-history-jsonl`, `contract-validation` | 复用生成绑定、保留取消链、受控错误渲染、会话分派及独立目录标题订阅 |
| `frontend/src/shared/` | `design-frontend-foundation` | `REQ-UI-03` | `contract-error-protocol` | 跨特性共享结构化错误辅助函数 |
| `frontend/src/components/ui/` | `design-frontend-foundation` | `REQ-UI-01`, `REQ-UI-03` | - | 完整 `#root` 焦点隔离模态原语 `Overlay`、弹窗/确认框/抽屉形态壳 `Modal`、提示条 `Toast`、加载/空/失败三态 `AsyncStateView`、无业务渲染边界原语 `ErrorBoundary` / `RenderFallback` 与日期时间展示组件 `DateTime` |
| `frontend/src/styles/`, `frontend/src/styles/workspace/` | `design-frontend-foundation` | `REQ-UI-01..02`, `NFR-05` | - | 双主题设计 token、窄窗抽屉布局与可继承减少动效规则（零 `!important`） |
| `frontend/src/features/workspace/` | `design-frontend-workspace` | `REQ-WS-03`, `REQ-MODEL-01`, `REQ-UI-01..03`, `NFR-05` | `contract-error-protocol`, `contract-validation` | 工作区外壳、精简左导轨（无空占位页）、窄窗抽屉、多页签保活、关闭确认与三态主题偏好 |
| `frontend/src/features/project/` | `design-frontend-workspace` | `REQ-WS-01..02`, `REQ-UI-03` | `contract-error-protocol`, `contract-validation` | 项目分页、归档区与重新启用、归档和删除前置检查、异常项目提示 |
| `frontend/src/features/session/` | `design-frontend-session` | `REQ-WS-02..03`, `REQ-EXEC-01..03`, `REQ-TOOL-03`, `REQ-COLLAB-02..03`, `REQ-HIST-01..03`, `REQ-UI-03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 双坐标 Query Cache、21 种事件分派与归约、生命周期和目录写操作 |
| `frontend/src/features/run/` | `design-frontend-session` | `REQ-EXEC-01..03`, `REQ-COLLAB-02..03` | `contract-error-protocol`, `contract-events` | 提交回执关联、用户消息确认后清草稿、提交期停止意图、按 Run 停止及流增量拼接 |
| `frontend/src/features/agent/`, `frontend/src/features/agent/history/`, `frontend/src/features/agent/output/`, `frontend/src/features/agent/output/tools/` | `design-frontend-agent` | `REQ-EXEC-01..04`, `REQ-MODEL-02`, `REQ-TOOL-01`, `REQ-TOOL-03`, `REQ-COLLAB-01..03`, `REQ-HIST-01..03`, `REQ-UI-01`, `REQ-UI-03`, `NFR-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 主/子代理对话流与锚点保活分页、输入与模型/审批选择器、纯监控懒加载 `SubagentDeck`、主代理冻结审批卡片、通用工具面板与各工具专属实现及全量未知/零值统计 |
| `frontend/src/features/timing/` | `design-frontend-agent` | `REQ-EXEC-02` | - | 独立毫秒耗时格式化与等宽数字展示组件（零 `agent/` 反向依赖） |

## 2. 完整目标源码目录树

> 描述最终理想目标态的全部源码目录与文件（不省略包与文件，不含已淘汰旧机制与碎片小包；仅跳过构建产物 `bin/`、`dist/`、依赖缓存 `node_modules/`、临时目录及 Wails 自动生成目录 `frontend/bindings/`）。

### 仓库根目录

```text
Praxis/
├── AGENTS.md                            # 项目级 Agent 规范、错误处理约定与架构文档入口索引
├── CLAUDE.md                            # 指向 AGENTS.md 的符号链接
├── code-style.md                        # Go / TS 代码风格、并发边界与反模式规范
├── design-style.md                      # 桌面工作台视觉与交互设计风格参考
├── RULE.md                              # 前端样式红线（严禁 CSS !important 等）
├── README.md                            # 项目说明、构建命令与人工验收指引
├── .architecture/                       # 渐进式三层架构文档体系（见 .architecture/INDEX.md）
├── docs/
│   └── protocols/
│       └── providers.md                 # OpenAI / Anthropic 协议差异与兼容参考
├── backend/                             # Go 后端（core + sdk + internal）与 Wails 3 桌面壳
└── frontend/                            # React + TypeScript 桌面前端工作台
```

### `backend/`

```text
backend/
├── main.go                              # 桌面应用入口与 Wails 3 启动（启用原生 SingleInstance）[design-wails]
├── Taskfile.yml                         # Wails 绑定生成、前端构建、随包 ripgrep 准备与 Go 打包任务定义
├── go.mod                               # Go 模块定义与依赖清单
├── go.sum                               # Go 依赖校验和
├── .golangci.yml                        # Go 静态检查配置
├── AGENTS.md                            # 后端目录补充约定
├── build/                               # Wails 桌面打包与 Windows 资源配置（不含 bin/ 产物）
│   ├── appicon.png                      # 应用图标源文件
│   ├── config.yml                       # Wails 3 构建与开发环境配置
│   ├── prepare_ripgrep.go               # 按目标架构下载并校验 SHA256 的随包 ripgrep 准备脚本
│   └── windows/
│       ├── icon.ico                     # Windows 图标
│       ├── info.json                    # Windows 版本元信息
│       └── wails.exe.manifest           # Windows DPI 与兼容清单
├── core/                                # 唯一跨层共享数据结构包（零内部与第三方依赖）[design-core | contract-history-jsonl]
│   ├── project.go                       # Project 与 active/archived 状态及校验
│   ├── session.go                       # Session 元数据、状态与 ApprovalMode
│   ├── agent.go                         # AgentState、AgentRole、AgentDefinition 与定义集合
│   ├── model.go                         # ProviderProtocol、ModelChoice、Usage 与 Timing 快照
│   ├── history.go                       # HistoryHeader、HistoryEntry（Message/Summary含RetainedOffsets与CompactionStats/ModelRequestError/ModelRequestInterrupted/RunSummary）、UsageTotals、RunStats、CompactionStats、AgentTotals 与 Failure
│   ├── history_content.go               # 5 类 ContentBlock（text/thinking/reasoning_state/tool_call/tool_result）
│   ├── event.go                         # 项目与会话双坐标事件、RunNotStarted 与两种正式运行终态
│   └── error.go                         # 稳定 ErrorCode、结构化 Error（Code/Params/Cause）与 errors.Is/AsType 原语
├── sdk/                                 # 纯 Go SDK 唯一应用门面、B1 外部入参校验与项目/会话 CRUD 入口（供 Wails 与未来 Flutter 嵌入）[design-sdk | contract-validation]
│   ├── app.go                           # App 构造、项目注册表、应用准入与排空、本次新建空会话退出清理
│   ├── validate.go                      # B1 外部入参唯一一次校验与规范化（供全部宿主共享）
│   ├── projects.go                      # 项目分页、路径判重、归档启用与删除准入、关联会话清理
│   ├── sessions.go                      # 会话创建、分页检索、条件改名、审批更新、打开与关闭删除协调、日志定位
│   ├── runs.go                          # 会话准入后直接提交任务、按双坐标停止与处理审批
│   ├── models.go                        # 启动期只读模型目录与默认审批模式查询方法
│   └── events.go                        # 面向宿主的事件订阅注册入口（直接投递 core.Event）
├── wails/                               # 极薄 Wails 3 桌面宿主壳（仅依赖 backend/sdk 与 backend/core，不重复校验入参）[design-wails]
│   ├── app.go                           # Wails 3 生命周期、原生 SingleInstance、启动容错与 SDK 装配
│   └── bindings/
│       ├── bindings.go                  # 5 组桌面绑定服务与 EventBridge 聚合注册入口
│       ├── projects.go                  # 项目管理、会话创建与列表、条件改名、审批设置、删除及目录选择
│       ├── sessions.go                  # 会话搜索、冷打开、关闭与历史分页桌面绑定（转发至 sdk/sessions）
│       ├── runs.go                      # 任务提交、Run 停止与主代理审批裁决桌面绑定（转发至 sdk/runs）
│       ├── models.go                    # 启动状态、只读模型目录与默认审批模式桌面绑定（转发至 sdk/models）
│       ├── commands.go                  # 系统本地文件/主日志定位与安全外部链接打开桌面绑定
│       ├── events.go                    # 静态注册事件 praxis:session_event 并投影 sdk/events 至前端
│       ├── history.go                   # 面向桌面前端的去 reasoning_state 历史与统计 DTO 映射
│       ├── errors.go                    # 脱敏安全错误包装与 ServiceOptions.MarshalError 序列化出口
│       ├── reveal_file_windows.go       # Windows 资源管理器安全传参定位文件/目录
│       └── reveal_file_other.go         # macOS / Linux 平台文件/目录定位
└── internal/                            # 纯 Go 内部实现（严禁依赖 Wails，单向依赖 core）
    ├── bootstrap/                       # [design-bootstrap | REQ-WS-03, REQ-MODEL-01, REQ-TOOL-01..02, REQ-COLLAB-03, REQ-HIST-02]
    │   ├── application.go               # 运行依赖装配、首启初始化与失败逆序清理
    │   ├── configuration.go             # 启动期配置加载与校验接入
    │   ├── coordinator.go               # Naming、Hook 分发器、Coordinator 及会话构造依赖装配
    │   └── tools.go                     # 内置工具按宿主环境自动探测与注册装配
    ├── platform/                        # 内部基础设施原语（不对外暴露）[design-platform | REQ-WS-01, REQ-EXEC-02, REQ-TOOL-01, REQ-UI-03, NFR-03]
    │   ├── id.go                        # UUIDv7、前缀 ID 生成、主代理 ID 派生与资源名安全校验
    │   ├── path.go                      # 跨平台路径等价键、通用路径规范化、内部目录防逃逸解析与目录元数据刷盘 SyncDir
    │   ├── logging.go                   # praxis.log 结构化运行诊断日志（含风险审核明细）
    │   └── timing.go                    # 跨模块共用的单调时钟秒表 Span（产出只读 *core.Timing 快照）
    ├── config/                          # [design-config | REQ-WS-02, REQ-MODEL-01..02]
    │   ├── dataroot.go                  # 固定 .praxis 数据根目录与子路径解析
    │   ├── defaults.go                  # 首启空目录自动补齐基础 JSON 与默认 primary/delegate 定义
    │   ├── load.go                      # Config 聚合加载入口、JSON/YAML 基础解码与结构化错误构造
    │   ├── models.go                    # models.json 与 auth.json 加载及消费字段校验
    │   ├── agents.go                    # agents/<id>/AGENT.md 解析与必需角色校验
    │   └── settings.go                  # 全局审批默认、网络代理及可选标题模型
    ├── storage/                         # [design-storage | contract-history-jsonl | REQ-WS-01..02, REQ-HIST-01..03]
    │   ├── sqlite/
    │   │   ├── database.go              # praxis.db 缺失初始化、版本及表结构核验、连接生命周期
    │   │   ├── project.go               # 项目元数据、路径唯一、分页与状态更新
    │   │   └── session.go               # 会话归属、目录查询、条件改名、审批与删除
    │   └── history/
    │       ├── agent_log.go             # 日志持有者、首次写入、按 Agent 读写、刷盘与关闭
    │       ├── loader.go                # 跨 Agent 有界并行冷开、主首屏、轻量统计扫描与未闭合片段
    │       ├── codec.go                 # 历史行严格紧凑编解码（去冗余时间戳与全上报计数）与版本门禁
    │       ├── file.go                  # 私有物理行追加与回退、偏移校验、顺向与反向块扫描
    │       └── recover.go               # 物理尾部检测、半行备份与截断
    ├── core/                            # 项目、会话、命名与主子任务
    │   ├── project/                     # [design-project | REQ-WS-01..03, REQ-EXEC-01]
    │   │   └── project.go               # 项目身份、共享启用状态和本项目会话注册表
    │   ├── naming/                      # [design-naming | REQ-WS-02, REQ-MODEL-01]
    │   │   └── naming.go                # 首问标题与可选智能优化、条件写入和后台任务回收
    │   ├── session/                     # [design-session | REQ-WS-02..03, REQ-EXEC-01..02, REQ-TOOL-03, REQ-HIST-01..03]
    │   │   ├── session.go               # 四态准入、在途排空与资源释放、审批发布和主子名册
    │   │   ├── agent.go                 # 主/子统一 Agent 身份与原子 lastResult（Outcome + Totals）摘要缓存
    │   │   └── history.go               # 冷开恢复与未闭合运行补写、历史分页、上下文读取、写入成功后的历史事件
    │   └── run/                         # [design-run, design-run-loop | REQ-WS-03, REQ-EXEC-01..04, REQ-COLLAB-01..03]
    │       ├── coordinator.go               # 主任务独占槽、提交检查、用户消息强制刷盘与正式运行交接
    │       ├── compact.go                   # 会话空闲期主动上下文压缩占槽（StartCompaction）与同步刷盘
    │       ├── subagent_group.go            # 绑定当次主 Run 的 subagents map、配额、汇报队列（供 report_to_main 与 wait_subagent）与同生共死收尾
    │       ├── control.go                   # 按 Run 停止、按 Session 停运与主代理审批裁决路由
    │       ├── run.go                       # 主子 Run、冻结工具与审批、运行期事件、模型尝试与结算
    │       ├── loop.go                      # [design-run-loop] 单 Agent ReAct 多轮循环 Execute（注入共享 Emitter、按轮补齐 EventSource.TurnID、驱动预算/压缩/工具批）与 LoopCallback.OnTurnEnded
    │       ├── turn.go                      # [design-run-loop] 单轮预算压缩检查（非流式）、模型推理（流式）、工具批直调落盘与 turn_started/ended 闭合
    │       ├── settle.go                    # 主 Run 结算前级联停子、run_summary 刷盘与 run_exited_uncommitted 收口
    │       ├── approval/                    # [design-approval | REQ-TOOL-03]
    │       │   ├── gate.go                  # 仅主代理的冻结参数人工审批挂起、单次裁决、取消失效、互斥 Outcome 枚举、OnWaitingChanged 回调与共享 Emitter 投递
    │       │   └── review.go                # auto 模式非流式风险审核（异常保守降级转人工、详情入 praxis.log，用量汇入 Run 统计）
    │       ├── toolexecution/               # [design-toolexecution | REQ-TOOL-01..03]
    │       │   └── executor.go              # 不可用即时回执、两步参数准备、只读并发/写串行调度、toolBatch 批次载体与共享 Emitter 进度投递
    │       └── hook/                        # [design-hook | REQ-WS-02, REQ-EXEC-01..02, REQ-TOOL-01]
    │           ├── dispatcher.go            # 不可变顺序 Hook 分发器（nil 安全、无锁并发读）
    │           └── hooks.go                 # 只读输入与专用拒绝值、运行结果、模型、工具和压缩观察接口
    ├── context/                         # [design-context | REQ-EXEC-04]
    │   ├── builder.go                   # 初始 ModelContext 构建（Build）、增量演进（Append）与已加载延迟工具清单（LoadedTools）
    │   ├── budget.go                    # 单 Run 预算检查（Budget.Check/Observe/Reset：实测 input_tokens 锚点、前缀散列缓存与 90% 高水位判定）
    │   └── compress.go                  # 无状态压缩器 Compressor（自动 Compress 与主动 Compact：滚动摘要与压缩 Hook 编排）
    ├── modelcall/                       # [design-modelcall | REQ-MODEL-02, REQ-EXEC-02]
    │   ├── client.go                    # 纯净抽象模型请求接口 Client（非流式 Complete、流式 Stream、增量回调与块保序组装）及非侵入计时装饰器 WithTiming
    │   └── retry.go                     # 通用重试函数 Retry（可选总超时、MaxAttempts、阶梯退避、传参 retryCount 与跨尝试用量聚合）
    ├── provider/                        # [design-provider | contract-events | REQ-MODEL-02, REQ-EXEC-02]
    │   ├── provider.go                  # 模型协议抽象接口（非流式 Complete 与流式 Stream）、请求/响应/流式增量与用量定义
    │   ├── codec.go                     # 三大协议共享 JSON 对象解析与必填非空字段校验原语
    │   ├── usage.go                     # 三大协议非流式与流式共享的可选用量容错解码与非负校验
    │   ├── tool_call_ids.go             # 跨协议工具调用 ID 规范化与兼容处理
    │   ├── router/
    │   │   └── router.go                # 按 Provider 类型分发到具体协议实现（Complete 与 Stream）
    │   ├── httpclient/
    │   │   └── http.go                  # 代理策略 HTTP 客户端（区分普通请求与流式读空闲超时）与严格上游错误响应脱敏
    │   ├── streaming/
    │   │   ├── sse.go                   # SSE 事件流解码器
    │   │   └── stream.go                # 流式读取与取消收敛封装
    │   ├── openai_chat/
    │   │   ├── provider.go              # OpenAI Chat Completions 协议实现入口（Complete 与 Stream）
    │   │   ├── encoder.go               # Chat Completions 请求编码（非流式/流式共享）
    │   │   ├── decoder.go               # Chat Completions 非流式 JSON 与流式 SSE 解码
    │   │   ├── protocol.go              # Chat Completions 协议结构
    │   │   └── protocol_chunk.go        # Chat Completions 流分片结构
    │   ├── openai_responses/
    │   │   ├── provider.go              # OpenAI Responses 协议实现入口（Complete 与 Stream）
    │   │   ├── encoder.go               # Responses 请求编码与同源推理状态续传（非流式/流式共享）
    │   │   ├── decoder.go               # Responses 非流式 JSON 与流式 SSE 解码
    │   │   ├── protocol.go              # Responses 协议结构
    │   │   ├── protocol_events.go       # Responses 流式事件载荷
    │   │   └── protocol_items.go        # Responses 输入/输出条目结构
    │   └── anthropic/
    │       ├── provider.go              # Anthropic Messages 协议实现入口（Complete 与 Stream）
    │       ├── encoder.go               # Anthropic 请求编码、缓存边界与思考块处理（非流式/流式共享）
    │       ├── decoder.go               # Anthropic 非流式 JSON 与流式 SSE 解码
    │       ├── protocol.go              # Anthropic 协议结构
    │       ├── protocol_blocks.go       # Anthropic 内容块与推理块结构
    │       └── protocol_events.go       # Anthropic SSE 事件结构
    └── tools/                           # [design-tools | REQ-TOOL-01..02, REQ-COLLAB-01..02]
        ├── tool.go                      # 工具接口、两步 PreparedCall、能力声明与结构化 ToolResult
        ├── registry.go                  # 全局已注册内置业务工具表与按角色筛选视图
        ├── toolset.go                   # Agent 冻结授权工具集（初始/延迟目录、FilterLoaded、Resolve 与最小只读委派校验）
        ├── discovery.go                 # list_tools / load_tools 延迟发现与原子加载实现
        ├── read_file.go                 # 本地 UTF-8 文件读取工具（支持按 1 基行号区间或 UTF-8 字节偏移分段读取）
        ├── search_files.go              # 基于随包 ripgrep (rg) 的本地只读搜索工具（免审批、可委派、支持跨目录与非 Git .gitignore）
        ├── apply_patch.go               # 本地代码补丁写入工具（支持相对项目与绝对目标路径）
        ├── apply_patch_parse.go         # 跨平台补丁语法解析与目标路径规范化校验
        ├── shell.go                     # 本地终端命令工具（bash 与 Windows 专属 powershell，支持任意工作目录，非进程沙箱）
        ├── shell_encoding_windows.go    # Windows 终端输出按行 UTF-8 兜底解码（合法 UTF-8 直通，非法按控制台/OEM 代码页转换）
        ├── shell_encoding_other.go      # 非 Windows 平台终端输出零开销透传
        ├── subagent.go                  # 主子协作工具（list_subagents/start_subagent/wait_subagent 直出，模板查询/取消延迟加载，report_to_main）
        └── spill.go                     # 超长工具输出流式截断与当前会话私有转存路径管理
```

### `frontend/`

```text
frontend/
├── index.html                           # Vite 页面入口
├── package.json                         # 前端依赖与脚本（React 19.2）
├── package-lock.json                    # 依赖锁文件
├── vite.config.ts                       # Vite 构建配置
├── tsconfig.json                        # TypeScript 应用编译配置
├── tsconfig.node.json                   # TypeScript Node 脚本编译配置
├── eslint.config.js                     # ESLint 静态检查配置
├── AGENTS.md                            # 前端 React 版本与 Hooks 写法约束
├── LAYOUT.md                            # 桌面工作区布局规范说明
├── STYLE.md                             # 前端样式组织规范说明
├── scripts/
│   └── sync-assets.mjs                  # 构建产物同步至 backend/frontend/dist/
└── src/
    ├── main.tsx                         # React 挂载入口与确定样式加载顺序
    ├── vite-env.d.ts                    # Vite 类型声明
    ├── app/                             # [design-frontend-foundation | REQ-UI-01..03, NFR-05]
    │   ├── App.tsx                      # 应用根组件（样式入口与根工作区挂载）
    │   ├── WorkspaceErrorBoundary.tsx   # 顶层渲染异常兜底边界
    │   └── error-boundary.css           # 错误边界样式
    ├── api/                             # [design-frontend-foundation | contract-error-protocol, contract-events | REQ-EXEC-02, REQ-MODEL-01..02, REQ-TOOL-01, REQ-UI-03]
    │   ├── index.ts                     # API 模块统一导出
    │   ├── bindings.ts                  # Wails 3 生成绑定调用包装（保留 CancellablePromise 与 RuntimeError.cause 归约）
    │   ├── errors.ts                    # 编译期穷尽错误码渲染表（组 A+B/C/D）与受控 params 格式化
    │   ├── events.ts                    # 单点订阅静态事件，按会话分派并独立转发目录标题
    │   ├── projects.ts                  # 项目和会话元数据分页、改名及独立审批设置、目录选择
    │   ├── sessions.ts                  # 会话搜索、冷打开与关闭接口封装
    │   ├── agents.ts                    # Run 启停、按 offset 历史分页与主代理审批裁决封装
    │   ├── models.ts                    # 启动状态、只读模型目录与默认审批模式查询封装
    │   └── commands.ts                  # 本地文件定位、主日志定位与系统外部链接打开封装
    ├── shared/                          # [design-frontend-foundation | REQ-UI-03]
    │   └── errors.ts                    # 跨特性共享结构化错误辅助函数
    ├── components/
    │   └── ui/                          # [design-frontend-foundation | REQ-UI-01, REQ-UI-03]
    │       ├── index.ts                 # UI 基础组件导出
    │       ├── Overlay.tsx              # 模态浮层底层隔离原语（#root inert、嵌套栈与焦点陷阱）
    │       ├── Modal.tsx                # 基于 Overlay 的对话框、二次确认框与侧滑抽屉形态壳
    │       ├── Toast.tsx                # 轻量操作反馈提示条（useEffectEvent 稳定定时）
    │       ├── AsyncStateView.tsx       # 统一“加载中 / 真实为空 / 加载失败+就地重试”视图
    │       ├── ErrorBoundary.tsx        # 无业务渲染错误边界原语与局部降级卡片 RenderFallback
    │       └── DateTime.tsx             # 无内置样式的统一日期/时间格式化与语义化 <time> 组件
    ├── features/
    │   ├── workspace/                   # [design-frontend-workspace | REQ-WS-03, REQ-MODEL-01, REQ-UI-01..03, NFR-05]
    │   │   ├── index.ts                 # 工作区模块导出
    │   │   ├── ProjectWorkspace.tsx     # 主工作区外壳（精简导轨、窄窗抽屉目录、页签、启动故障引导）
    │   │   ├── SessionWorkspace.tsx     # 多会话页签保活容器
    │   │   ├── WorkspaceHeader.tsx      # 顶部页签栏、目录刷新与子代理进度入口
    │   │   ├── WorkspaceRail.tsx        # 左侧精简导航导轨（无空占位入口）
    │   │   ├── useProjectWorkspace.ts   # 工作区整体状态、closing/deleting 与确认弹窗编排 Hook
    │   │   ├── useWorkspaceData.ts      # 工作区初始化、启动故障识别与非破坏性目录刷新 Hook
    │   │   ├── useWorkspaceCommands.ts  # 会话输入区快捷命令（/new 新建会话、/compact [focus] 主动压缩上下文）
    │   │   ├── useSessionPage.ts        # 单会话页签状态衔接 Hook
    │   │   ├── useColorTheme.ts         # 浅/深/跟随系统三态主题 Hook
    │   │   ├── themePreference.ts       # 本地主题偏好持久化
    │   │   ├── sessionPreference.ts     # 本地工作区视图偏好持久化
    │   │   └── styles.css               # 工作区组件样式
    │   ├── project/                     # [design-frontend-workspace | REQ-WS-01..02, REQ-UI-03]
    │   │   ├── ProjectsPanel.tsx        # 分页目录、归档区和异常项目提示
    │   │   ├── ProjectOverview.tsx      # 项目概览、新建会话（archived 禁点）与编辑/删除入口
    │   │   ├── NewProjectDialog.tsx     # 目录选择/手填路径注册项目弹窗
    │   │   ├── EditProjectDialog.tsx    # 项目名称与 active/archived 状态编辑弹窗（路径只读）
    │   │   ├── SessionActions.tsx       # 会话条件重命名/定位主日志/删除操作菜单
    │   │   ├── sessionMenuPlacement.ts  # 菜单视口位置自适应计算
    │   │   ├── projectGroups.ts         # 项目分组、关键字与会话 ID 精确过滤逻辑
    │   │   ├── useProjectData.ts        # 项目目录、损坏清单、创建/编辑/级联删除与 deleting 状态 Hook
    │   │   ├── types.ts                 # 项目与目录视图类型定义
    │   │   ├── navigation.css           # 目录导航样式
    │   │   ├── styles.css               # 项目面板样式
    │   │   └── theme.css                # 项目面板主题变量
    │   ├── session/                     # [design-frontend-session | contract-history-jsonl, contract-events | REQ-WS-02..03, REQ-EXEC-01..02, REQ-HIST-01..03]
    │   │   ├── sessionQueries.ts        # 会话查询键、首屏缓存、实时历史追加、按代理订阅输出与销毁
    │   │   ├── applySessionEvent.ts     # 事件纯归约、名册、统计和三种主任务终态处理
    │   │   ├── SessionPanel.tsx         # 单个已打开会话主容器（AsyncStateView 三态承载）
    │   │   ├── SessionEmptyState.tsx    # 空工作区或新建会话引导态
    │   │   ├── useSessionCatalog.ts     # 全局会话目录加载与搜索 Hook
    │   │   ├── useSessionData.ts        # 单会话先订后开、失败重试与事件订阅 Hook
    │   │   ├── useSessionCommands.ts    # 会话新建、条件改名、日志定位、关闭和删除操作
    │   │   └── styles.css               # 会话容器样式
    │   ├── run/                         # [design-frontend-session | contract-events | REQ-EXEC-01..03, REQ-COLLAB-02..03]
    │   │   ├── useRunSubmission.ts      # 关联 RunID、保留草稿至用户消息确认、处理事件早于回执
    │   │   ├── useRunControl.ts         # 暂存回执前停止意图，按具体 RunID 停止提交或运行
    │   │   └── streaming.ts             # 流式文本、思考与工具增量纯拼接函数
    │   ├── agent/                       # [design-frontend-agent | contract-history-jsonl, contract-error-protocol, contract-events | REQ-EXEC/TOOL/COLLAB/HIST/MODEL-02]
    │   │   ├── AgentSessionPanel.tsx    # 主会话局部流订阅与可收起子代理面板组合布局
    │   │   ├── AgentConversation.tsx    # 单 Agent 对话流、向上翻页锚点保活与实时流渲染
    │   │   ├── AgentTaskInput.tsx       # 输入框、模型/推理/审批选择器与停止按钮
    │   │   ├── ApprovalModeSelect.tsx   # 会话级审批模式（ask/auto/bypass/继承全局）选择器
    │   │   ├── SlashCommandMenu.tsx     # 输入区 /new 快捷指令菜单
    │   │   ├── SubagentDeck.tsx         # 纯监控子代理名册总览、按需懒加载详情与独立停子（无审批）
    │   │   ├── ToolApprovals.tsx        # 主代理冻结参数全量确认卡片（含忙碌态与错误反馈）
    │   │   ├── useAgentData.ts          # 按代理分页查询、实时增量合并、历史子代理懒加载及回收
    │   │   ├── useAgentTaskInput.ts     # 输入草稿、快捷键与斜杠指令处理 Hook
    │   │   ├── useInputPickers.ts       # Provider/模型/推理档位选择 Hook（空目录不虚构预选）
    │   │   ├── modelUsage.ts            # 会话及各 Agent 全量累计用量与未知/零值区分格式化
    │   │   ├── types.ts                 # Agent、历史条目与工具展示类型
    │   │   ├── styles.css               # Agent 面板基础样式
    │   │   ├── composer.css             # 输入区与选择器样式
    │   │   ├── conversation.css         # 对话流容器样式
    │   │   ├── subagent-deck.css        # 子代理总览与详情样式
    │   │   ├── theme.css                # Agent 模块主题变量
    │   │   ├── history/
    │   │   │   └── entries.ts           # 工具调用/回执配对与连续回复分组纯变换
    │   │   └── output/
    │   │       ├── EntryHistory.tsx     # 历史条目列表与向上分页触发渲染
    │   │       ├── EntryView.tsx        # 5 类业务历史记录、委派任务卡片与摘要分派视图
    │   │       ├── StreamingViews.tsx   # 运行期实时流式输出视图
    │   │       ├── ThinkingDetails.tsx  # 思考过程折叠展示组件
    │   │       ├── MarkdownViews.tsx    # Markdown 安全渲染视图
    │   │       ├── OutputStatus.tsx     # 完成/失败/中断/未确认落盘终态徽章
    │   │       ├── MessageTiming.tsx    # 单条消息与执行汇总耗时/用量标注
    │   │       ├── CopyIconButton.tsx   # 一键复制按钮
    │   │       ├── messageLinks.ts      # 消息内路径与链接安全处理
    │   │       ├── conversation.css     # 输出对话流样式
    │   │       ├── styles.css           # 输出卡片、通用工具面板、差异与终端样式
    │   │       └── tools/               # 通用工具面板抽象与各具体工具逻辑/UI 实现
    │   │           ├── index.ts         # 工具面板公共导出入口
    │   │           ├── definition.ts    # 工具面板契约、边界基础解析、组 D 错误码状态映射与跨平台路径/字节辅助
    │   │           ├── ToolPanel.tsx    # 通用工具面板外壳（折叠账本行 + 仪器域展开体）与分组分派容器
    │   │           ├── shared.tsx       # 跨工具复用的转存路径横幅、结构化参数与自适应回执正文原语
    │   │           ├── registry.ts      # 工具注册表与按名分派入口（未注册工具回退 generic）
    │   │           ├── terminal.tsx     # bash 与 powershell 统一终端工具逻辑、UI 与冻结审批预览实现
    │   │           ├── readFile.tsx     # read_file UTF-8 字节文件读取工具逻辑、UI 与审批详情实现
    │   │           ├── applyPatch.tsx   # apply_patch 跨平台补丁差异工具逻辑、UI 与冻结审批预览实现
    │   │           ├── discovery.tsx    # list_tools / load_tools 工具目录精简清册逻辑与 UI 实现
    │   │           ├── subagent.tsx     # 主子协作工具（委派/等待汇报/取消/主动汇报）独立卡片逻辑与 UI 实现
    │   │           └── generic.tsx      # 通用兜底工具（含未来扩展工具）参数/输出面板实现
    │   └── timing/                      # [design-frontend-agent | REQ-EXEC-02]
    │       ├── DurationLabel.tsx        # 等宽数字时长展示组件
    │       ├── timing.ts                # 毫秒时长格式化工具
    │       └── styles.css               # 时长标签样式
    └── styles/                          # [design-frontend-foundation | REQ-UI-01..02, NFR-05]
        ├── global.css                   # 全局基础重置与字体设置
        ├── common.css                   # 通用辅助样式与可继承减少动效 token（零 !important）
        ├── praxis-theme.css             # 浅色主题设计 token 定义
        ├── theme-dark.css               # 深色主题设计 token 覆写
        ├── workspace.css                # 工作区样式汇总入口
        └── workspace/
            ├── base.css                 # 工作区基础元素样式
            ├── layout.css               # 工作区主网格与桌面分栏布局
            ├── navigation.css           # 侧栏、目录与页签布局样式
            ├── dialogs.css              # 模态弹窗与抽屉样式
            ├── responsive.css           # 桌面窄窗抽屉覆盖层响应式规则
            ├── theme-shell.css          # 外壳主题颜色映射
            ├── theme-navigation.css     # 导航与页签主题颜色映射
            ├── theme-dialogs.css        # 弹窗与抽屉主题颜色映射
            └── theme-responsive.css     # 窄窗抽屉主题颜色映射
```
