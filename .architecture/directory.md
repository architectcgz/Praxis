---
id: directory
layer: directory
access: writable-by-agent
rule: 描述最终目标态的完整代码目录架构；仅在目录、模块或核心文件设计或实现结构变化时同步维护（仅跳过构建产物、依赖缓存与自动生成物），不写代码行号与函数级细节。
read_when: 从代码路径反查所属设计与需求，或从需求/设计精确直达目标源码位置时读取。
---

# Praxis 目标代码目录架构

## 1. 代码 <-> 设计 <-> 需求总映射

| 代码路径 | 所属模块设计 | 关联需求（REQ） | 依赖契约 | 职责 |
| --- | --- | --- | --- | --- |
| `backend/main.go` | `design-bootstrap` | `REQ-CHAN-01`, `REQ-MODEL-01`, `NFR-01` | `contract-error-protocol` | 纯 Go 单文件子命令 CLI（`serve`/`chat`/`init`/`doctor`/`status`）与优雅退出入口 |
| `backend/core/` | `design-core` | `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01`, `REQ-HIST-03` | `contract-error-protocol`, `contract-events`, `contract-history-jsonl` | 零外部依赖共享领域模型、工具定义、模型能力、轨迹记录、6 变体事件与 8 类错误 |
| `backend/internal/platform/` | `design-platform` | `REQ-EXEC-02`, `REQ-TOOL-01`, `NFR-01` | `contract-error-protocol`, `contract-validation` | UUIDv7 ID、安全资源名、跨平台路径防逃逸、单实例锁、脱敏轮转日志与秒表 |
| `backend/internal/config/` | `design-config` | `REQ-MODEL-01..02`, `REQ-CHAN-01`, `REQ-MEM-01`, `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation` | 唯一数据目录解析、首启模板生成、`config.yaml` + `secrets.env` + `agents/*/AGENT.md` 加载校验与诊断 |
| `backend/internal/storage/transcript/` | `design-storage` | `REQ-HIST-01..03`, `REQ-COLLAB-03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | `v:2` 可分析 JSONL 轨迹引擎、O(1) 尾行备份恢复、单趟前扫与单 FD 追加写入 |
| `backend/internal/storage/sqlite/` | `design-storage` | `REQ-HIST-01..02`, `REQ-PROACT-01..02`, `REQ-CHAN-01` | `contract-error-protocol`, `contract-validation` | `praxis.db` WAL 初始化、`schema_migrations` 顺序迁移与 `rooms`/`room_bindings`/`schedules`/`kv_state` 仓储 |
| `backend/internal/memory/` | `design-memory` | `REQ-MEM-01..02` | `contract-error-protocol`, `contract-validation` | `ScopedView` 私聊/群聊强隔离、原子 Markdown 局部修补、档案预算与纯 Go CJK 二元组检索 |
| `backend/internal/skill/` | `design-skill` | `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation` | `SKILL.md` 三级扫描、前缀缓存稳定目录渲染、`load_skill` 只读工具与路径放行列表 |
| `backend/internal/toolcore/` | `design-toolcore` | `REQ-TOOL-01..02`, `REQ-COLLAB-03` | `contract-error-protocol`, `contract-validation` | 两阶段 `Tool` 协议、分槽注册表、平面冻结 `ToolSet`、`PathGuard` 守卫与 `OutputSpill` 溢盘 |
| `backend/internal/tools/` | `design-tools` | `REQ-TOOL-01..02`, `REQ-MEM-01..02`, `REQ-PROACT-01`, `REQ-COLLAB-03` | `contract-error-protocol`, `contract-validation` | 精简内置工具集（文件、纯 Go 搜索、原生 Shell、代理安全 SSRF 联网、作用域记忆、定时与 `ask_agent`） |
| `backend/internal/mcp/` | `design-mcp` | `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation` | 7x24 MCP 监督协程、2 秒宽限非阻塞启动、退避重连、`list_changed` 串行刷新与远端工具适配 |
| `backend/internal/provider/` | `design-provider` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation` | 三大协议薄封装（官方/中转/国产兼容）、能力开关、路径感知 URL、CJK 估算与共享代理传输 |
| `backend/internal/modelcall/` | `design-modelcall` | `REQ-MODEL-02`, `REQ-EXEC-02`, `REQ-HIST-03` | `contract-error-protocol`, `contract-events` | 纯净 `Complete`/`Stream` 请求器、计时装饰与防重复流式抖动退避重试 |
| `backend/internal/context/` | `design-context` | `REQ-EXEC-04`, `REQ-COLLAB-01`, `REQ-MEM-01` | `contract-history-jsonl`, `contract-error-protocol` | `BuildForAgent` 视角投影与连续 `user` 合并、O(1) `seq` 预算、运行边界压缩与预压缩记忆提炼 |
| `backend/internal/approval/` | `design-approval` | `REQ-TOOL-03`, `REQ-CHAN-03`, `REQ-PROACT-01` | `contract-error-protocol`, `contract-events`, `contract-validation` | 本地安全白名单、5 分钟超时人工审批门控、提示屏障、专用模型风险审核与无人值守策略 |
| `backend/internal/toolexec/` | `design-toolexec` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `contract-validation` | 工具批两阶段准备冻结、串行审批门控、只读有界并行/写串行调度与溢盘收口 |
| `backend/internal/engine/` | `design-engine` | `REQ-EXEC-01..04`, `REQ-COLLAB-01..03`, `REQ-PROACT-01..02` | `contract-history-jsonl`, `contract-events`, `contract-error-protocol` | `Engine`、单协程 `Room` 邮箱 Actor、`FloorController`、`RunLoop`、`JobRunner` 与同步 `AskAgent` |
| `backend/internal/proactive/` | `design-proactive` | `REQ-PROACT-01..02` | `contract-error-protocol`, `contract-validation` | 5 段 Cron 解析与免打扰判定、过期 `once` 收敛、隔离定时调度与默认开启双冷却主动关怀 |
| `backend/internal/channel/` | `design-channel` | `REQ-CHAN-01..02`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation` | 统一多渠道与 `RoomTransport`、流式节流降级、QQ `BotPool`/`RoomAnchorPool` 与终端调试通道 |
| `backend/internal/daemon/` | `design-daemon` | `REQ-CHAN-01..03`, `REQ-EXEC-01..04`, `REQ-PROACT-01..02` | `contract-events`, `contract-error-protocol`, `contract-validation` | 主人认证与 `/bindroom`、跨机器人 400ms 去重与锚点采集、16 项斜杠控制、显式审批与 `/reload` |
| `backend/internal/bootstrap/` | `design-bootstrap` | `REQ-MODEL-01`, `REQ-TOOL-01`, `REQ-HIST-02`, `NFR-01` | `contract-error-protocol` | 严格无环 DAG 装配、`RuntimeSnapshot` 原子切换、初始化/诊断与逆序优雅关闭 |

## 2. 完整目标源码目录树

### `backend/`

```text
backend/
├── main.go                                 # 子命令 CLI 入口（serve / chat / init / doctor / status）[design-bootstrap]
├── Taskfile.yml                            # 无 CGO 跨平台单文件构建与静态检查任务
├── core/                                   # [design-core | REQ-EXEC-02, REQ-MODEL-02, REQ-HIST-01, REQ-HIST-03]
│   ├── agent.go                            # AgentSpec、AgentBinding 与群聊成员定义
│   ├── error.go                            # 8 类 AppError、脱敏 ErrorSummary 与错误提取辅助
│   ├── event.go                            # 6 变体 StreamEvent 与进展/审批/发言权/终态载荷
│   ├── model.go                            # ModelCatalog、ModelProfile、ModelCapabilities 与 TokenUsage
│   ├── room.go                             # RoomMeta、RoomKind、ApprovalMode 与 RoomStatus
│   ├── tool.go                             # 跨层共享 ToolDefinition（解耦 provider 与 tools）
│   └── transcript.go                       # v:2 JSONL 轨迹 5 种记录类型与 ContentBlock
└── internal/
    ├── platform/                           # [design-platform | REQ-EXEC-02, REQ-TOOL-01, NFR-01]
    │   ├── id.go                           # UUIDv7 生成、ValidSlug 与 Windows 保留名判定
    │   ├── lock_unix.go                    # Unix 非阻塞单实例文件锁
    │   ├── lock_windows.go                 # Windows 非阻塞单实例文件锁
    │   ├── logging.go                      # praxis.log 脱敏轮转结构化日志器
    │   ├── path.go                         # PathKey、NormalizePath 与 ResolveInRoot 防逃逸原语
    │   └── timing.go                       # 单调时钟秒表 Span（LatencyMs / TTFTMs）
    ├── config/                             # [design-config | REQ-MODEL-01..02, REQ-CHAN-01, REQ-MEM-01]
    │   ├── agents.go                       # agents/*/AGENT.md YAML frontmatter 与正文解析校验
    │   ├── dataroot.go                     # 唯一 ResolveDataRoot 与全部标准子路径解析
    │   ├── defaults.go                     # 首启与 praxis init 默认 config.yaml / secrets.env / AGENT.md 模板
    │   ├── doctor.go                       # praxis doctor 配置、密钥与环境健康自检
    │   ├── load.go                         # config.yaml 加载、${VAR} 解析与全量/热重载交叉校验
    │   └── secrets.go                      # secrets.env（0600）与 OS 环境变量密钥解析器
    ├── storage/
    │   ├── transcript/                     # [design-storage | REQ-HIST-01..03, REQ-COLLAB-03]
    │   │   ├── codec.go                    # v:2 JSONL 向前兼容编解码（SetEscapeHTML(false)）
    │   │   ├── log.go                      # 单 FD 句柄、单调 seq 追加、批量刷盘与截断回滚
    │   │   ├── recover.go                  # O(1) 尾行完整性检查、logs/corrupt 备份截断与单趟前扫
    │   │   └── store.go                    # c2c / rooms / jobs 段文件与定时任务日志路径管理
    │   └── sqlite/                         # [design-storage | REQ-HIST-01..02, REQ-PROACT-01..02, REQ-CHAN-01]
    │       ├── database.go                 # praxis.db WAL 打开与嵌入式 schema_migrations 顺序迁移
    │       ├── kv.go                       # kv_state 读写与主动关怀单事务原子计数更新
    │       ├── rooms.go                    # rooms 与 room_bindings 跨机器人群映射仓储
    │       └── schedules.go                # schedules 仓储（含 WHERE enabled = 1 部分唯一索引）
    ├── memory/                             # [design-memory | REQ-MEM-01..02]
    │   ├── search.go                       # 零 SQLite 依赖纯 Go CJK 二元组 + ASCII BM25 检索器
    │   ├── store.go                        # profile/notes/rooms/agents 原子读写、patch 替换与预算提醒
    │   └── view.go                         # ScopedView（C2C / 群聊强隔离 / 定时任务视图）
    ├── skill/                              # [design-skill | REQ-TOOL-01..02]
    │   ├── catalog.go                      # workspace > agent > global 三级 SKILL.md 扫描与校验
    │   ├── render.go                       # 确定性按名排序静态目录渲染与绑定过滤
    │   └── tool.go                         # 只读免审批 load_skill 工具（实时读盘）
    ├── toolcore/                           # [design-toolcore | REQ-TOOL-01..02, REQ-COLLAB-03]
    │   ├── pathguard.go                    # 默认拦截 DataRoot 与敏感凭据路径、放行绑定技能与溢盘只读
    │   ├── registry.go                     # 静态内置 + 外部源 ReplaceSource 分槽与平面 ToolSet 快照
    │   ├── spill.go                        # 超长输出溢盘转存（10 MiB 硬上限）与过期清理
    │   └── tool.go                         # 两阶段 Tool 接口、Function[Args]、Environment 与策略
    ├── tools/                              # [design-tools | REQ-TOOL-01..02, REQ-MEM-01..02, REQ-PROACT-01, REQ-COLLAB-03]
    │   ├── bundle.go                       # BuildBuiltinTools 内置工具集合装配
    │   ├── collab/
    │   │   └── ask_agent.go                # 轻量同步只读专项咨询 ask_agent 工具
    │   ├── fs/
    │   │   ├── edit.go                     # write_file（原子写）与 edit_file（精确唯一替换）
    │   │   ├── read.go                     # read_file 与 list_dir
    │   │   └── search.go                   # 纯 Go 目录遍历检索（PATH 含 rg 时可选加速）
    │   ├── memory/
    │   │   └── tools.go                    # memory_read / memory_write / memory_search / memory_delete
    │   ├── schedule/
    │   │   └── tools.go                    # schedule_create / schedule_list / schedule_delete
    │   ├── shell/
    │   │   ├── encoding_other.go           # 非 Windows 终端输出解码
    │   │   ├── encoding_windows.go         # Windows 控制台 UTF-8 编码适配
    │   │   └── shell.go                    # 宿主机原生终端命令执行与超时截留
    │   └── web/
    │       ├── fetch.go                    # 代理兼容 SSRF 防护 web_fetch、HTML 提取与字符集检查
    │       └── ssrf.go                     # 目标主机/重定向 IP 校验与直连 DialContext 钉扎
    ├── mcp/                                # [design-mcp | REQ-TOOL-01..02]
    │   ├── manager.go                      # 7x24 服务器监督协程、2s 启动宽限、退避重连与热重载
    │   └── tool.go                         # 远端工具适配、JSON 对象入参校验与 allow/deny glob 过滤
    ├── provider/                           # [design-provider | REQ-MODEL-02, REQ-EXEC-02]
    │   ├── http.go                         # 共享代理 NewHTTPTransport、路径感知 NormalizeBaseURL 与体积上限
    │   ├── provider.go                     # Provider 接口、Router、有界流驱动、工具 ID 归一与 CJK 估算
    │   ├── anthropic/
    │   │   ├── decode.go                   # Anthropic Messages 响应与流式事件解码
    │   │   ├── encode.go                   # 能力驱动的缓存、thinkingMode 与结构化输出编码
    │   │   └── provider.go                 # Anthropic 官方 SDK 适配与错误分类
    │   ├── openai_chat/
    │   │   ├── decode.go                   # 容错解码（stop+tool_calls 归一、非连续索引、reasoning_content）
    │   │   ├── encode.go                   # 能力驱动的 maxTokensField、缓存键与思考格式编码
    │   │   └── provider.go                 # OpenAI Chat 及兼容中转/国产模型适配
    │   └── openai_responses/
    │       ├── decode.go                   # OpenAI Responses 非流式与流式解码
    │       ├── encode.go                   # OpenAI Responses 原生编码与同源推理续传
    │       └── provider.go                 # OpenAI Responses 官方 SDK 适配
    ├── modelcall/                          # [design-modelcall | REQ-MODEL-02, REQ-EXEC-02, REQ-HIST-03]
    │   ├── client.go                       # 纯净 Complete/Stream、保序组装与 WithTiming 装饰器
    │   └── retry.go                        # 抖动退避、Retry-After（<=60s）与已发射可见增量禁重试
    ├── context/                            # [design-context | REQ-EXEC-04, REQ-COLLAB-01, REQ-MEM-01]
    │   ├── budget.go                       # O(1) (shapeKey, anchoredSeq) 上下文预算估算
    │   ├── builder.go                      # BuildForAgent 多 Agent 视角投影与连续 user 合并
    │   └── compress.go                     # 运行边界安全压缩、第三人称摘要与 BeforeCompact 记忆提炼
    ├── approval/                           # [design-approval | REQ-TOOL-03, REQ-CHAN-03, REQ-PROACT-01]
    │   ├── gate.go                         # 本地白名单、5 分钟超时门控、提示屏障与无人值守策略评估
    │   └── review.go                       # auto 模式专用低成本 reviewModel 结构化风险审核
    ├── toolexec/                           # [design-toolexec | REQ-TOOL-01..03]
    │   └── executor.go                     # 两阶段 Prepare 冻结 -> 串行审批 -> 只读并行/写串行 -> 溢盘
    ├── engine/                             # [design-engine | REQ-EXEC-01..04, REQ-COLLAB-01..03, REQ-PROACT-01..02]
    │   ├── ask.go                          # 同步内存只读 AskAgent 实现
    │   ├── engine.go                       # Engine 房间注册表、懒加载驱逐与全局关闭
    │   ├── floor.go                        # 群聊 FloorController（handoff/freeform/节奏/防循环/抢占）
    │   ├── job.go                          # 隔离定时任务 JobRunner 与单行交接投递
    │   ├── loop.go                         # 无状态 ReAct RunLoop 与 trace/run_end 落盘
    │   └── room.go                         # 单协程 Room Actor、roomTask 串行邮箱与非阻塞控制面
    ├── proactive/                          # [design-proactive | REQ-PROACT-01..02]
    │   ├── cron.go                         # 5 段 Cron 解析推进与跨午夜免打扰时段判定
    │   └── scheduler.go                    # 持久化定时唤醒、过期 once 收敛与双冷却主动关怀循环
    ├── channel/                            # [design-channel | REQ-CHAN-01..02, REQ-COLLAB-01..02]
    │   ├── hub.go                          # 统一 Channel/RoomTransport 接口、分段与多渠道 Hub
    │   ├── throttle.go                     # ThrottledStream 节流器（1800 字分段、杜绝重复气泡降级）
    │   ├── console/
    │   │   └── console.go                  # 本地终端交互调试通道（praxis chat）
    │   └── qq/
    │       ├── anchors.go                  # RoomAnchorPool 被动锚点管理与零丢失借锚点中继策略
    │       ├── client.go                   # TokenProvider、markdown:auto 自动降级、C2C 流式与群发送
    │       ├── gateway.go                  # WS 长连接、心跳 ACK 看门狗、Resume 与消息去重
    │       └── pool.go                     # 1..5 QQ 官方机器人 BotPool 并发管理
    ├── daemon/                             # [design-daemon | REQ-CHAN-01..03, REQ-EXEC-01..04, REQ-PROACT-01..02]
    │   ├── controls.go                     # 16 项斜杠控制与显式 /y /n 审批快路径解析处理
    │   ├── ingress.go                      # 主人配对、/bindroom、C2C 防抖与群跨机器人 400ms 去重
    │   └── service.go                      # 守护协调服务、事件投影、主动调度衔接与 /reload 协调
    └── bootstrap/                          # [design-bootstrap | REQ-MODEL-01, REQ-TOOL-01, REQ-HIST-02, NFR-01]
        ├── app.go                          # 严格无环 DAG 装配、RuntimeSnapshot 原子切换与逆序关闭
        └── cli.go                          # InitWorkspace / RunDoctor / ReadStatus 入口实现
```
