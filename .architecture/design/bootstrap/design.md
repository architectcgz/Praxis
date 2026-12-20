---
id: design-bootstrap
layer: module
access: read-only
covers: [REQ-MODEL-01, REQ-TOOL-01, REQ-HIST-02, NFR-01]
depends: [contract-error-protocol, design-platform, design-config, design-storage, design-memory, design-skill, design-toolcore, design-tools, design-mcp, design-provider, design-modelcall, design-context, design-approval, design-toolexec, design-engine, design-proactive, design-channel, design-daemon]
read_when: 修改单向无环 DAG 启动装配、多渠道并发运行、配置原子热重载、CLI 子命令引导或逆序资源优雅关闭时读取。
---

# 单向装配与生命周期引导（`bootstrap`）设计

## 1. 职责与非职责

- **负责**：
  - 为 `backend/main.go` 全部 CLI 子命令（`praxis serve`、`praxis chat`、`praxis init`、`praxis doctor`、`praxis status`）提供确定性的初始化与装配入口，支持通过 `--data-dir` 启动多个相互独立的 Agent 进程。
  - 按严格单向无环 DAG 顺序构建全部运行时组件，彻底消除反向回调注入或循环依赖。
  - 装配并并发运行所有已启用的外部渠道（`telegram` 与/或单机器人 `qq`），在显式 `--console` / `praxis chat` 或无外部渠道启用时切换至本地 `console` 交互通道。
  - 协调 `/reload` 零停机热重载（原子替换 `config.Holder` 快照、刷新技能目录、审批策略、主动策略与 MCP，保持在线 Telegram 长轮询与 QQ 长连接不断线；渠道凭据发生变更时提示需重启生效）。
  - 维护初始化回滚与逆序优雅关闭栈：装配中途任意步骤失败时自动按逆序释放已获取资源；收到 `SIGINT`/`SIGTERM` 时在受控超时预算内有序关闭全部子系统并释放单实例锁。
- **不负责**：
  - 不解析命令行参数（由 `backend/main.go` 各子命令独立 `flag.FlagSet` 解析后传入选项结构体）。
  - 不承载业务对话逻辑、消息路由或数据库表细节。

## 2. 对外接口

### 构造与装配依赖

- `Assemble(ctx context.Context, opts Options) (*App, error)`：按完整 DAG 装配常驻服务或本地交互实例，返回持有全部根句柄的 `*App`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `bootstrap` | `InitWorkspace(ctx context.Context, dataDir string) (InitReport, error)` | 对应 `praxis init`：解析数据目录并生成默认 `config.yaml`、`secrets.env`、`agents/primary/AGENT.md` 与 `memory/profile.md` |
| `bootstrap` | `RunDoctor(ctx context.Context, dataDir string) DoctorReport` | 对应 `praxis doctor`：全面核验配置、密钥变量、Telegram 与 QQ 渠道配置、人设、技能、目录权限与 SQLite 可用性 |
| `bootstrap` | `ReadStatus(ctx context.Context, dataDir string) (StatusSummary, error)` | 对应 `praxis status`：只读检查单实例锁活跃状态、已启用渠道（Telegram/QQ）、房间数与定时任务概况 |
| `bootstrap` | `Assemble(ctx context.Context, opts Options) (*App, error)` | 按无环 DAG 顺序构建日志、锁、SQLite、记忆、技能、工具、MCP、模型、引擎、主动调度、并发渠道与守护服务 |
| `App` | `Run(ctx context.Context) error` | 启动后台 MCP 监督器（2 秒快速宽限）、主动调度器与全部已启用渠道并发协程，阻塞直至 `ctx` 取消或通道致命退出 |
| `App` | `reload(ctx context.Context) (daemon.ReloadReport, error)`（内部，作为 `daemon.Dependencies.Reload` 注入） | 加载校验新配置与技能，原子替换 `config.Holder` 快照，同步更新 `approval`/`proactive`/`mcp`，并检测渠道凭据变更提示 |
| `App` | `Close(ctx context.Context) error` | 严格逆序关闭全部渠道与守护 -> 主动调度 -> 引擎（全房间刷盘闭句柄）-> MCP -> SQLite -> 日志 -> 单实例锁 |

## 3. 依赖契约

- 消费的下层端口：全部 `internal/**` 模块，是全仓唯一顶层依赖汇聚点。
- 遵守的共享契约：`contract-error-protocol`（装配失败主错优先、关闭多错记录与 `ErrConflict(instance_locked)`）。

## 4. 核心数据结构与状态不变量

- **热重载快照容器（`config.Holder`）**：
  - 存放不可变 `*config.Snapshot`（含模型目录、`Agents`、`Telegram`/`QQ`/`Approval`/`Proactive`/`Proxy`/`Skills`/`Rooms`/`MCP`），运行热路径零锁读取；仅在 `/reload` 全量解析与校验全部通过后原子替换，失败时旧快照保持 100% 不变。
- **确定性单向装配顺序不变量**：
  1. `config.ResolveDataRoot` -> `config.EnsureDefaults`（按需）-> `platform.AcquireInstanceLock` -> `platform.OpenLogger`；
  2. `config.Load` -> `config.NewHolder`；
  3. `sqlite.Open`（执行 `schema_migrations`）-> `transcript.NewStore`；
  4. `memory.NewStore` -> `skill.NewStore` -> `provider.NewHTTPTransport`（统一供模型、Telegram 长轮询、QQ API 与 `web_fetch` 复用）-> `provider.NewRouter` -> `modelcall.WithTiming(modelcall.NewClient)`；
  5. `toolcore.NewOutputSpill` -> `toolcore.NewRegistry`（注册 `tools.NewBuiltins` + `skill.NewLoadSkillTool` + `engine.NewAskAgentTool`）-> `mcp.NewManager`；
  6. `approval.NewGate` -> `toolexec.NewExecutor` -> `context.NewCompressor` -> `engine.NewEngine`（随后调用 `ask_agent` 绑定函数）；
  7. `proactive.NewScheduler` -> 渠道选择与并发构造（`telegram.New` 与/或 `qq.New`，或 `console.New`/`console.NewGroup`）-> `daemon.NewService`。
- **多渠道并发运行不变量**：`App.Run(ctx)` 为每个已启用渠道启动独立协程共享同一个子 `ctx` 并由 `sync.WaitGroup` 汇聚；任一渠道返回非取消错误时立即取消子 `ctx` 停止其余渠道，保证一致退出。
- **无环与防泄漏不变量**：步骤 N 失败时自动执行步骤 `N-1 .. 1` 的清理函数，绝不残留未关闭文件句柄、孤儿 MCP 子进程或未释放的单实例锁。

## 5. 关键流程与并发/异常边界

- **正常启动与退出流程**：`main` 解析子命令 -> `Assemble` 构建 `*App` -> `App.Run(sigCtx)` 并发运行 MCP、调度器与全部已启用渠道 -> 收到信号退出 `Run` -> `App.Close(shutdownCtx)` 在受控预算内按严格逆序收尾。
- **并发与锁边界**：配置快照读路径完全无锁；`reload` 由单互斥锁串行化防止同时发起两次 `/reload` 交错替换。
- **失败与取消边界**：`praxis serve` 若无法获取目标数据目录单实例锁立即返回清晰错误退出（不同 `--data-dir` 互不冲突）；若某个外部 MCP 启动慢或不可达，2 秒宽限后继续启动主流程不阻塞。

## 6. 代码落点

- 根路径：`backend/internal/bootstrap/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（将 `bootstrap` 作为唯一顶层组合根，消除双向回调装配）**：每个下层模块构造时只需明确注入所依赖的上游接口，结构一眼可读且任意包都可以独立构建验证。
- **取舍 2（同机多 Agent 协作依靠多进程 `--data-dir` 隔离，单进程专注并发多渠道单 Bot）**：避免单进程内复杂的机器人池与多角色状态耦合，每个实例生命周期自包含、可独立升级重启与监控。
