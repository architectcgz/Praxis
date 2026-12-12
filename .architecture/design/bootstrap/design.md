---
id: design-bootstrap
layer: module
access: read-only
covers: [REQ-WS-03, REQ-MODEL-01, REQ-TOOL-01, REQ-TOOL-02, REQ-COLLAB-03]
depends: [contract-error-protocol, design-core, design-platform, design-config, design-storage, design-provider, design-modelcall, design-context, design-tools, design-approval, design-toolexecution, design-hook, design-session, design-run, design-run-loop]
read_when: 开发或修改应用启动初始化、默认配置补齐接入、内置工具注册、内部依赖装配拓扑或资源收尾关闭时读取。
---

# 启动装配与运行时组装（`bootstrap`）设计

## 1. 职责与非职责

- **负责**：
  - 为 `backend/sdk.Open` 提供单一确定性装配入口 `Assemble`：严格按依赖拓扑顺序完成 `.praxis/` 目录就绪、`praxis.log` 打开、内置工具注册表冻结、首启默认配置补齐与只读配置加载、会话元数据库显式初始化与独立存储打开、能力引擎构建，以及 `internal/core/run.Coordinator` 与 `internal/core/session.Service` 组装。
  - 在启动任意步骤失败时按逆序释放已打开的底层资源（SQLite 连接、日志文件句柄），防止启动失败残留文件句柄泄漏。
  - 提供 `Runtime.CloseResources`，供 `sdk.App.Close` 在停运全部任务、关闭全部 `SessionLog` 并清理本次新建空会话后，统一收尾关闭 SQLite 与日志句柄。
- **不负责**：
  - 严禁引入 Wails、桌面单实例锁（归属 `backend/main.go` 与 `backend/wails/`）或任何前端/界面依赖。
  - 不承担业务方法路由、B1 外部入参校验、会话状态机、任务调度或运行期配置热重载（分别归属 `sdk`、`core/session`、`core/run` 与 `config`）。
  - 不维护自定义进程级可变业务单例（仅在启动期通过 `slog.SetDefault(logger.Slog())` 将 `praxis.log` 注册为标准库默认诊断日志器），也不执行具体工具逻辑或磁盘编解码。

## 2. 对外接口

### 构造与装配依赖

- 纯包级无状态装配函数，由 `backend/sdk.Open` 调用：
  - 入参 `Options`：仅接收可选的宿主事件发射函数 `Emit func(core.Event)`、可选的内部扩展 `Hooks *hook.Dispatcher` 与测试可替换时钟 `Now func() time.Time`；数据根目录固定由 `config.ResolveDataRoot()` 解析，不接受环境变量覆写。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `bootstrap` | `Assemble(ctx context.Context, opts Options) (*Runtime, error)` | 按确定性拓扑完成目录、日志、工具表、配置、会话库初始化与存储打开、引擎与核心运行域装配，产出 `*Runtime`；任一步失败立即逆序关闭已开资源并透传 `*core.Error` |
| `bootstrap` | `RegisterBuiltinTools(spill tools.OutputSpill, policy config.Policy) *tools.ToolRegistry` | 构造并冻结全局工具注册表：注册可配置业务工具（`read_file`、`search_files`（注入解析得到的随包 `rg` 路径）、`apply_patch`、`bash`）并保留系统内置元工具与主子协作工具名，供 `config.Load` 与运行期只读共享 |
| `bootstrap` | `LoadInitialConfig(ctx context.Context, root config.DataRoot, registry *tools.ToolRegistry) (*config.Config, error)` | 执行目录就绪、首启不覆写默认补齐（`O_EXCL`）与 `config.Load` 全量消费字段校验，产出全进程不可变共享 `*config.Config` |
| `Runtime` | `CloseResources(ctx context.Context) error` | 关闭 SQLite 连接与 `praxis.log` 日志句柄；多步清理均遇错时主错优先并用 `errors.Join` 保留次错 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`backend/internal/config`、`backend/internal/storage/{project,session}`、`backend/internal/provider`、`backend/internal/modelcall`、`backend/internal/context`、`backend/internal/tools`、`backend/internal/core/run`（含 `approval`、`toolexecution`、`hook`）与 `backend/internal/core/session`。
- 遵守的共享契约：`contract-error-protocol`（启动失败统一返回结构化 `*core.Error` 并在边界单点记 `praxis.log`）。

## 4. 核心数据结构与状态不变量

- **`Runtime` 装配结果容器（只读字段，交付 `sdk.App` 托管生命周期）**：
  - 持有 `DataRoot config.DataRoot`、`Config *config.Config`、`ProjectStore projectstorage.Store`、`SessionStore *sessionstorage.Store`、`Sessions *session.Service`、`Coordinator *run.Coordinator` 与 `Logger *platform.Logger`。
- **强顺序拓扑不变量**：
  1. **日志先于配置与存储**：`.praxis/` 目录就绪后立即打开 `praxis.log` 并通过 `slog.SetDefault(logger.Slog())` 注册为进程默认诊断日志器，确保配置语法错、SQLite 初始化或打开失败以及各内部模块经 `slog` 输出的诊断信息均完整脱敏落盘；
  2. **工具注册表先于配置加载**：必须先冻结 `ToolRegistry` 再调用 `config.Load`，使 `tools.json` 校验能够实时核验未注册工具名与禁止配置系统内置工具；
  3. **会话库显式初始化与异常重建先于就绪**：由装配层先调用 `sessionstorage.Initialize` 完成首启缺失或空文件原子建库，再调用 `sessionstorage.Open` 以只打开不新建方式核验目标列；若 `Open` 返回 `storage.corrupted`，记录原始错误链至 `praxis.log` 并调用 `sessionstorage.Rebuild` 原子重建新库后重新 `Open`，避免异常库阻塞启动；
  4. **零两段式回填无环装配**：`run.Coordinator` 构造期不依赖 `session.Service`（按次接收 `*session.Session`），因此先构造 `Coordinator` 再作为最小端口 `RunCoordinator` 注入 `session.NewService`，彻底避免循环依赖或 `Set*` 后置绑定。
- **启动失败零泄漏不变量**：`Assemble` 内使用按逆序登记的清理栈；若任一步失败，立即释放已打开的 `SessionStore` 与 `Logger`，不遗留打开的 SQLite 文件锁。

## 5. 关键流程与并发/异常边界

- **正常装配流程**：
  `ResolveDataRoot & EnsureDirectories -> OpenLogger(praxis.log) & slog.SetDefault(logger.Slog()) -> NewOutputSpill & RegisterBuiltinTools -> LoadInitialConfig(InitializeDefaults + config.Load) -> sessionstorage.Initialize -> projectstorage.New & sessionstorage.Open（若返回 storage.corrupted 则记日志并调 sessionstorage.Rebuild 重建后重开） -> 组装 provider.Router / modelcall.WithTiming(modelcall.NewClient) / context.Compressor / approval.Gate / toolexecution.Executor / run.Loop -> run.NewCoordinator -> session.NewService -> 返回 *Runtime`。
- **并发与锁边界**：`Assemble` 为进程启动期单次同步执行，不启动后台常驻协程，也不持有进程级锁；装配完成后全部只读配置、工具注册表与无状态引擎供运行期多会话无锁并发复用。
- **失败与取消边界**：
  - 配置文件缺失、格式非法、工具名未注册或必需 Agent 缺失时，直接透传 `configuration.read_failed` / `configuration.invalid`（含受控 `path`/`field`/`reason`），同时把原始错误链写入 `praxis.log`；
  - `sessions.db` 若返回 `storage.corrupted`，先记录原始错误至 `praxis.log` 并经 `sessionstorage.Rebuild` 原子重建后重试打开；初始化、重建或重试打开仍失败时归类 `execution.storage_error`（或透传 `storage.corrupted`）；`ctx` 取消或启动超时归类 `application.startup_failed`；
  - 所有失败分支在返回前触发已登记资源的逆序清理。

## 6. 代码落点

- 根路径：`backend/internal/bootstrap/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（集中显式 Go 构造装配，不引入反射 DI 容器或全局单例）**：所有依赖关系与构造顺序在编译期一眼可见，避免隐式初始化顺序陷阱，也便于未来多宿主或测试构造隔离实例。
- **取舍 2（装配工具表早于配置加载、装配 `Coordinator` 早于 `session.Service`）**：一次单趟完成全部构造，无需任何后置 `Set*` 回调注入，从结构上锁定无环依赖。
- **取舍 3（将 `CloseResources` 拆出由 `sdk.App.Close` 编排收尾）**：停运 Run、关 `SessionLog` 与清理本次新建空会话都依赖 SQLite 仍处于打开态，拆出资源关闭步骤可保证严格收尾顺序且不把空会话追踪耦合进 `bootstrap`。
