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
| `backend/main.go` | `design-daemon` | `REQ-CHAN-01`, `NFR-01` | `contract-error-protocol` | 单文件常驻程序 CLI 入口与信号优雅退出 |
| `backend/core/` | `design-core` | `REQ-EXEC-02`, `REQ-MODEL-02`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 跨层共享领域模型、历史条目、统计、事件与稳定错误码 |
| `backend/internal/channel/` | `design-channel` | `REQ-CHAN-01..02` | `contract-error-protocol` | 跨平台通道接口、分段、流式节流降级器、QQ 官方客户端与终端通道 |
| `backend/internal/daemon/` | `design-daemon` | `REQ-CHAN-01..03`, `REQ-EXEC-01..04`, `REQ-PROACT-01..02` | `contract-events`, `contract-error-protocol` | 常驻守护编排、主人白名单/配对、防抖队列、指令、审批与主动执行 |
| `backend/internal/mcp/` | `design-tools`, `design-bootstrap` | `REQ-TOOL-01..02` | `contract-error-protocol`, `contract-validation` | 标准 MCP（stdio / Streamable HTTP）客户端生命周期、动态工具整槽刷新与 Tool 适配 |
| `backend/internal/memory/` | `design-memory` | `REQ-MEM-01..02` | `contract-error-protocol`, `contract-validation` | 本地可读长期档案 `profile.md`、命名笔记原子写入与关键词检索 |
| `backend/internal/proactive/` | `design-proactive` | `REQ-PROACT-01..02` | `contract-error-protocol`, `contract-validation` | 5 段 Cron 解析、SQLite 持久定时调度器与免打扰主动关怀心跳 |
| `backend/internal/bootstrap/` | `design-bootstrap` | `REQ-MODEL-01`, `REQ-TOOL-01..02`, `REQ-HIST-02` | `contract-error-protocol` | 启动依赖装配、默认文件初始化、内置工具注册与逆序资源清理 |
| `backend/internal/config/` | `design-config` | `REQ-MODEL-01..02`, `REQ-CHAN-01`, `REQ-PROACT-02`, `REQ-TOOL-01` | `contract-error-protocol`, `contract-validation` | 数据目录解析、首启模板补齐与只读模型/渠道/MCP/主动配置加载校验 |
| `backend/internal/storage/sqlite/` | `design-storage` | `REQ-HIST-01..03`, `REQ-PROACT-01` | `contract-error-protocol`, `contract-validation` | `praxis.db` 会话元数据、定时任务表与守护状态键值仓储 |
| `backend/internal/storage/history/` | `design-storage` | `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 追加式 JSONL 历史读写、冷开探针与物理尾部恢复 |
| `backend/internal/core/session/` | `design-session` | `REQ-EXEC-01..02`, `REQ-TOOL-03`, `REQ-HIST-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | 会话生命周期、可变工作目录、审批覆盖、主子名册与历史访问 |
| `backend/internal/core/run/` | `design-run`, `design-run-loop` | `REQ-EXEC-01..04`, `REQ-COLLAB-01..03` | `contract-history-jsonl`, `contract-error-protocol`, `contract-events` | Coordinator、主/子 Run、ReAct 循环、主动压缩与终态结算 |
| `backend/internal/core/run/approval/` | `design-approval` | `REQ-TOOL-03`, `REQ-CHAN-03` | `contract-error-protocol`, `contract-events`, `contract-validation` | 主代理高风险工具人工审批门控与 `auto` 模式风险评估 |
| `backend/internal/core/run/toolexecution/` | `design-toolexecution` | `REQ-TOOL-01..03` | `contract-error-protocol`, `contract-events`, `contract-validation` | 单轮工具批授权检查、参数冻结与只读并行/写串行调度 |
| `backend/internal/core/run/hook/` | `design-hook` | `REQ-EXEC-01..02`, `REQ-TOOL-01` | `contract-error-protocol` | 内核 5 组扩展切入点与按消费方隔离的强类型顺序分发器 |
| `backend/internal/context/` | `design-context` | `REQ-EXEC-04` | `contract-history-jsonl`, `contract-error-protocol`, `contract-validation` | 活跃上下文构建、预算估算与 90% 自动摘要压缩 |
| `backend/internal/provider/` | `design-provider` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events`, `contract-validation` | 基于官方 Go SDK 的 OpenAI Chat/Responses 与 Anthropic 薄封装适配、代理 HTTP 与有界事件流 |
| `backend/internal/modelcall/` | `design-modelcall` | `REQ-MODEL-02`, `REQ-EXEC-02` | `contract-error-protocol`, `contract-events` | 纯净模型调用客户端、流保序组装、计时装饰与指数重试 |
| `backend/internal/tools/` | `design-tools` | `REQ-TOOL-01..02`, `REQ-MEM-01..02`, `REQ-PROACT-01`, `REQ-COLLAB-01..02` | `contract-error-protocol`, `contract-validation` | 工具协议、注册表、文件/搜索/补丁/Shell/联网/记忆/定时/子代理工具与转存 |
| `backend/internal/platform/` | `design-platform` | `REQ-EXEC-02`, `REQ-TOOL-01`, `NFR-01` | `contract-error-protocol`, `contract-validation` | UUIDv7 ID、跨平台路径规范化、单实例文件锁、结构化日志与秒表 |

## 2. 完整目标源码目录树

### `backend/`

```text
backend/
├── main.go                              # 常驻服务与本地终端交互入口 [design-daemon]
├── Taskfile.yml                         # 跨平台单文件构建与检查任务
├── build/
│   └── prepare_ripgrep.go               # 按目标架构准备随包 ripgrep 二进制
├── core/                                # [design-core | REQ-EXEC-02, REQ-MODEL-02, REQ-HIST-01..03]
│   ├── agent.go                         # Agent 定义、角色、状态与累计统计模型
│   ├── error.go                         # 稳定错误码、参数白名单与结构化 Error
│   ├── event.go                         # 跨层业务事件信封与 20 种事件载荷
│   ├── history.go                       # JSONL 历史条目、运行汇总与分页模型
│   ├── history_content.go               # 消息内容块构造与推理续传脱敏
│   ├── model.go                         # 模型目录、选择坐标、用量与耗时结构
│   └── session.go                       # 主对话会话元数据与审批模式枚举
└── internal/
    ├── bootstrap/                       # [design-bootstrap | REQ-MODEL-01, REQ-TOOL-01..02, REQ-HIST-02]
    │   ├── application.go               # 确定性依赖装配与失败逆序清理
    │   ├── configuration.go             # 首启配置初始化与 HTTP/模型客户端构造
    │   ├── coordinator.go               # Hook、压缩器、审批门与 Coordinator 装配
    │   └── tools.go                     # 内置业务工具注册与宿主机 Shell 探测
    ├── channel/                         # [design-channel | REQ-CHAN-01..02]
    │   ├── channel.go                   # 统一 Channel/StreamWriter 接口、分段与节流降级器
    │   ├── console/
    │   │   └── console.go               # 本地终端交互调试通道
    │   └── qq/
    │       ├── client.go                # QQ 官方 Token 刷新、C2C 消息与 stream_messages 流式发送
    │       └── gateway.go               # QQ 官方 WebSocket 长连接、心跳、Resume 与去重
    ├── config/                          # [design-config | REQ-MODEL-01..02, REQ-CHAN-01, REQ-PROACT-02]
    │   ├── agents.go                    # agents/<id>/AGENT.md 解析校验
    │   ├── channels.go                  # channels.json 外部消息渠道配置加载与校验
    │   ├── dataroot.go                  # 数据根目录与配置/记忆/锁子路径解析
    │   ├── defaults.go                  # 首启默认 JSON 配置与陪伴/工作人设补齐
    │   ├── load.go                      # 全局只读配置聚合加载与 JSON 校验原语
    │   ├── mcp.go                       # mcp.json 外部 MCP Server 传输配置加载与校验
    │   ├── models.go                    # models.json 与 auth.json 加载及交叉校验
    │   └── settings.go                  # settings.json（审批、工作目录、代理、主动策略）校验
    ├── context/                         # [design-context | REQ-EXEC-04]
    │   ├── budget.go                    # 实测锚点与请求预算估算
    │   ├── builder.go                   # 活跃窗口构建与已加载工具追踪
    │   └── compress.go                  # 90% 阈值自动摘要压缩与主动压缩
    ├── core/
    │   ├── run/                         # [design-run, design-run-loop | REQ-EXEC-01..04, REQ-COLLAB-01..03]
    │   │   ├── compact.go               # 占槽主动上下文压缩与计账落盘
    │   │   ├── control.go               # 活跃快照、审批裁决、停止与优雅关闭
    │   │   ├── coordinator.go           # 单对话主槽独占准入与动态系统提示词拼装
    │   │   ├── loop.go                  # 单 Agent ReAct 多轮循环驱动
    │   │   ├── run.go                   # 主/子同构 Run 执行与模型尝试重试记录
    │   │   ├── settle.go                # 终态 run_summary 落盘与失败契约投影
    │   │   ├── subagent_group.go        # 最小权限子代理派生、汇报与同生共死回收
    │   │   ├── turn.go                  # 单轮模型流式请求与工具批调度衔接
    │   │   ├── approval/
    │   │   │   ├── gate.go              # 主代理高风险工具审批门控与待决表
    │   │   │   └── review.go            # auto 模式非流式结构化风险审核
    │   │   ├── hook/
    │   │   │   ├── dispatcher.go        # 按消费方隔离的强类型无锁顺序 Hook 分发器
    │   │   │   └── hooks.go             # 5 组扩展切入点值类型与接口定义
    │   │   └── toolexecution/
    │   │       └── executor.go          # 单轮工具批 6 步安全门控与读写并发调度
    │   └── session/                     # [design-session | REQ-EXEC-01..02, REQ-TOOL-03, REQ-HIST-01..03]
    │       ├── agent.go                 # 主/子代理运行状态与累计统计实体
    │       ├── history.go               # 历史读写、主动关怀入账与冷开中断恢复
    │       └── session.go               # 会话四态、可变工作目录、审批覆盖与排空关闭
    ├── daemon/                          # [design-daemon | REQ-CHAN-01..03, REQ-EXEC-01..04, REQ-PROACT-01..02]
    │   ├── commands.go                  # 快捷斜杠指令与待审批自然回复路由
    │   ├── proactive.go                 # 定时任务串行执行与主动关怀轻量静默判定
    │   └── service.go                   # 守护服务生命周期、主人配对、防抖队列与事件投影
    ├── mcp/                             # [design-tools, design-bootstrap | REQ-TOOL-01..02]
    │   ├── manager.go                   # 标准 MCP 客户端连接、list_changed 刷新与退出清理
    │   └── tool.go                      # MCP 远程工具到两阶段 tools.Tool 协议的适配与命名归一化
    ├── memory/                          # [design-memory | REQ-MEM-01..02]
    │   └── store.go                     # profile.md 与 notes/*.md 原子读写与关键词检索
    ├── modelcall/                       # [design-modelcall | REQ-MODEL-02, REQ-EXEC-02]
    │   ├── client.go                    # 非流式 Complete、流保序组装与计时装饰器
    │   └── retry.go                     # 瞬态上游故障指数退避重试
    ├── platform/                        # [design-platform | REQ-EXEC-02, REQ-TOOL-01, NFR-01]
    │   ├── id.go                        # UUIDv7 业务 ID 与安全资源名校验
    │   ├── lock_unix.go                 # Unix 单实例非阻塞文件锁
    │   ├── lock_windows.go              # Windows 单实例非阻塞文件锁
    │   ├── logging.go                   # praxis.log 结构化诊断日志器
    │   ├── path.go                      # 跨平台路径规范化与根目录防逃逸原语
    │   └── timing.go                    # 单调时钟秒表 Span
    ├── proactive/                       # [design-proactive | REQ-PROACT-01..02]
    │   ├── cron.go                      # 5 段 Cron 解析推进与免打扰时段判定
    │   └── engine.go                    # SQLite 持久定时调度器与主动关怀心跳循环
    ├── provider/                        # [design-provider | REQ-MODEL-02, REQ-EXEC-02]
    │   ├── provider.go                  # Provider 接口、统一流事件、用量校验、Schema 解码与体积估算
    │   ├── tool_call_ids.go             # 跨协议工具调用 ID 归一化（1..40 字节）
    │   ├── anthropic/
    │   │   ├── decode.go                # Anthropic Messages 非流式响应与 SDK 流累加解码
    │   │   ├── encode.go                # Anthropic Messages 请求参数、缓存与延迟工具编码
    │   │   └── provider.go              # Anthropic 官方 SDK 客户端薄封装与 HTTP 请求错误转换
    │   ├── httpclient/
    │   │   └── http.go                  # 代理 HTTP 客户端、流式读空闲超时与传输/契约错误转换
    │   ├── openai_chat/
    │   │   ├── decode.go                # OpenAI Chat Completions 非流式与流式响应解码
    │   │   ├── encode.go                # OpenAI Chat Completions 请求参数编码
    │   │   └── provider.go              # OpenAI 官方 SDK Chat Completions 薄封装
    │   ├── openai_responses/
    │   │   ├── decode.go                # OpenAI Responses 非流式与流式响应解码
    │   │   ├── encode.go                # OpenAI Responses 请求参数、推理重放与工具搜索编码
    │   │   └── provider.go              # OpenAI 官方 SDK Responses 薄封装
    │   ├── openaisdk/
    │   │   └── client.go                # OpenAI 官方 SDK 共享基址规范化、请求选项与 HTTP/SSE 错误转换
    │   ├── router/
    │   │   └── router.go                # 按协议路由与请求边界凭据注入
    │   └── streaming/
    │       └── stream.go                # 有界事件流通道驱动与取消关闭保护
    ├── storage/
    │   ├── history/                     # [design-storage | REQ-HIST-01..03]
    │   │   ├── agent_log.go             # 单 Agent 串行日志句柄与分页读取
    │   │   ├── codec.go                 # JSONL 记录编解码与损坏校验
    │   │   ├── file.go                  # 底层文件块读取与偏移扫描
    │   │   ├── loader.go                # 会话冷开扫描与子代理探针
    │   │   └── recover.go               # 不完整尾行备份与截断恢复
    │   └── sqlite/                      # [design-storage | REQ-HIST-01..03, REQ-PROACT-01]
    │       ├── database.go              # praxis.db 初始化、版本/结构核验与 WAL 开启
    │       ├── schedule.go              # 定时任务表与守护状态键值仓储
    │       └── session.go               # 会话元数据、工作目录与审批覆盖仓储
    └── tools/                           # [design-tools | REQ-TOOL-01..02, REQ-MEM-01..02, REQ-PROACT-01]
        ├── apply_patch.go               # 结构化补丁应用工具
        ├── apply_patch_parse.go         # 补丁文本解析器
        ├── discovery.go                 # 延迟工具发现与按需加载工具
        ├── memory.go                    # memory_read / memory_write / memory_search 工具
        ├── read_file.go                 # 按行号或字节读取本地文件工具
        ├── registry.go                  # 内置工具与外部工具源分槽整组替换注册表
        ├── schedule.go                  # schedule_create / schedule_list / schedule_delete 工具
        ├── search_files.go              # 基于 ripgrep 的代码与文本检索工具
        ├── shell.go                     # bash 与 powershell 终端命令工具
        ├── shell_encoding_other.go      # 非 Windows 终端输出解码
        ├── shell_encoding_windows.go    # Windows 控制台编码适配
        ├── spill.go                     # 超长工具输出自动溢盘转存
        ├── subagent.go                  # 主子代理委派、等待、取消与汇报工具
        ├── tool.go                      # 两阶段 Tool 协议、策略接口与公共路径检查
        ├── toolset.go                   # 单次 Run 工具集授权与延迟过滤
        └── web_fetch.go                 # HTTP/HTTPS 网页与文本抓取工具
```
