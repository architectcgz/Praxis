---
id: design-bootstrap
layer: module
access: read-only
covers: [REQ-WS-03, REQ-MODEL-01, REQ-TOOL-01, REQ-TOOL-02, REQ-COLLAB-03, REQ-HIST-02]
depends: [contract-error-protocol, design-core, design-platform, design-config, design-storage, design-provider, design-modelcall, design-context, design-tools, design-approval, design-toolexecution, design-hook, design-session, design-run, design-run-loop, design-naming]
read_when: 开发或修改应用启动初始化、默认配置补齐接入、内置工具自动探测注册、内部依赖装配拓扑或资源收尾关闭时读取。
---

# 启动装配与运行时组装（`bootstrap`）设计

## 1. 职责与非职责

- **负责**：
  - 为 `backend/sdk.Open` 提供单一确定性装配入口 `Assemble`：严格按依赖拓扑顺序完成 `.praxis/` 目录就绪、`praxis.log` 打开、内置工具按宿主环境自动探测注册、首启默认配置补齐与只读配置加载、统一元数据库显式初始化与独立存储打开、能力引擎构建，以及 Naming、Hook、Coordinator 与会话构造依赖的装配。
  - 在启动任意步骤失败时按逆序释放已打开的底层资源（SQLite 连接、日志文件句柄），防止启动失败残留文件句柄泄漏。
  - 提供 `Runtime.CloseResources`，供 `sdk.App.Close` 在停运全部任务、关闭全部 `SessionLog` 并清理本次新建空会话后，统一收尾关闭 SQLite 与日志句柄。
- **不负责**：
  - 严禁引入 Wails、桌面单实例锁（归属 `backend/main.go` 与 `backend/wails/`）或任何前端/界面依赖。
  - 不承担业务方法路由、B1 外部入参校验、会话状态机、任务调度或运行期配置热重载（分别归属 `sdk`、`core/session`、`core/run` 与 `config`）。
  - 不维护自定义进程级可变业务单例（仅在启动期通过 `slog.SetDefault(logger.Slog())` 将 `praxis.log` 注册为标准库默认诊断日志器），也不执行具体工具逻辑或磁盘编解码。

## 2. 对外接口

### 构造与装配依赖

- 纯包级无状态装配函数，由 `backend/sdk.Open` 调用：
  - `Options` 含必非空的事件发射函数 `Emitter`、必非空的后台任务父上下文 `Parent` 与可选受信任的内部 Hook 实现。固定数据根由 `config.ResolveDataRoot()` 定位。后台上下文由应用管理，不绑定启动方法的单次请求。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `bootstrap` | `Assemble(ctx context.Context, opts Options) (*Runtime, error)` | 按确定性拓扑完成目录、日志、工具表、配置、元数据库初始化与存储打开、引擎与核心运行域装配，产出 `*Runtime`；任一步失败立即逆序关闭已开资源并透传 `*core.Error` |
| `Runtime` | `CloseResources(ctx context.Context) error` | 仅在 SDK 完成排空后关闭连接池、数据库和私有 `logger`；平级错误汇总，清理次错不遮盖主错 |

> **包内私有**：`loadInitialConfig(ctx, root)` 在目录就绪后执行首启不覆写默认补齐（`O_EXCL`）与 `config.Load` 全量消费字段校验，产出全进程不可变共享 `*config.Config`；`registerBuiltinTools() *tools.ToolRegistry` 构造并冻结全局内置业务工具注册表（无条件注册 `read_file`、`search_files`（注入解析得到的随包 `rg` 路径）、`apply_patch`；按宿主机自动探测结果按需注册 `bash` 与 Windows 专属 `powershell`，其中 Windows 探测 `bash` 时跳过 WSL 桩并结合 `PATH`、`git.exe` 反推与常见默认安装目录，探测 `powershell` 时优先 `pwsh` 7+ 并回退 `powershell.exe` 5.1，存在 `bash` 时将 `powershell` 注册为延迟加载、缺失 `bash` 时将 `powershell` 注册为初始直出；缺失任一命令解释器均仅经 `slog.Info` 记入 `praxis.log` 而不阻断启动）。

## 3. 依赖契约

- 消费平台、配置、工具、模型调用、`storage/sqlite`、`storage/history`、`core/naming`、`core/run` 及其执行子包。SDK 管理实体注册。
- 遵守的共享契约：`contract-error-protocol`（启动失败统一返回结构化 `*core.Error` 并在边界单点记 `praxis.log`）。

## 4. 核心数据结构与状态不变量

- **`Runtime` 装配结果容器（只读字段，交付 `sdk.App` 托管生命周期）**：
  - 对外暴露数据根、冻结配置、SQLite 数据库、历史存储、命名组件、Coordinator 和会话构造依赖，包内私有持有底层诊断日志句柄 `logger`、HTTP 连接池与启动前默认 `*slog.Logger`（`Assemble` 成功后均保证非空，由 `CloseResources` 统一收尾释放）。主身份名取 `Config.Agents.Primary().Name`，已有日志用文件头。
- **强顺序拓扑不变量**：
  1. **日志先于装配、配置与存储**：`.praxis/` 目录就绪后立即打开 `praxis.log` 并通过 `slog.SetDefault(logger.Slog())` 注册为进程默认诊断日志器，确保宿主命令工具探测记录、配置语法错、SQLite 初始化或打开失败以及各内部模块经 `slog` 输出的诊断信息均完整脱敏落盘；
  2. **宿主自适应工具注册**：仅将当前宿主机实际可用的命令工具注册进只读 `ToolRegistry`，未探测到的解释器不占位、不暴露，避免无效调用与审批打扰；
  3. **数据就绪**：`sqlite.Initialize` 仅在 `praxis.db` 缺失时初始化，`sqlite.Open` 严格校验已有库；构造 History，无全量项目预加载、无历史预建。
  4. **单向装配**：先装配模型客户端与 Naming（向 `naming.New` 仅注入 `UpdateTitle` 与 `Complete` 最小函数依赖），再将同一 Naming 实例作为两项观察者与其他受信 Hook 注册到 Dispatcher，交给执行组件与 Coordinator。不反向注入调度器到会话。
- **启动失败零泄漏不变量**：`Assemble` 内使用按逆序登记的清理栈；若任一步失败，立即释放已打开的数据库与 `Logger`，不遗留打开的 SQLite 文件锁。

## 5. 关键流程与并发/异常边界

- **正常装配流程**：
  `ResolveDataRoot -> EnsureDirectories -> OpenLogger -> NewOutputSpill -> registerBuiltinTools -> loadInitialConfig -> sqlite.Initialize/Open -> history.New -> provider.Router -> modelcall.WithTiming -> naming.New -> hook.NewDispatcher -> context.Compressor / approval.Gate / toolexecution.Executor -> run.NewCoordinator -> Runtime`（向 `run.CoordinatorDependencies` 直接注入 `Compressor` 与 `Executor`）。
- **并发与锁边界**：`Assemble` 为进程启动期单次同步执行，不启动后台常驻协程，也不持有进程级锁；装配完成后全部只读配置、工具注册表与无状态引擎供运行期多会话无锁并发复用。
- **失败与取消边界**：
  - 配置文件缺失、格式非法或必需 Agent 缺失时，直接透传 `configuration.read_failed` / `configuration.invalid`（含受控 `path`/`field`/`reason`），同时把原始错误链写入 `praxis.log`；
  - 元数据库损坏或版本不兼容时保留文件，明确报告 `storage.corrupted` 或 `storage.incompatible_version`，权限与 I/O 故障返回 `execution.storage_error`。停止启动，不自动重建、替换、导入或删除数据。取消或超时归类 `application.startup_failed`；
  - 所有失败分支在返回前触发已登记资源的逆序清理。

## 6. 代码落点

- 根路径：`backend/internal/bootstrap/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（集中显式 Go 构造装配，不引入反射 DI 容器或全局单例）**：所有依赖关系与构造顺序在编译期一眼可见，避免隐式初始化顺序陷阱，也便于未来多宿主或测试构造隔离实例。
- **取舍 2（宿主命令环境零子进程冷启动探测）**：通过文件系统与 `PATH` 规则直接定位 `bash` 与 `pwsh`/`powershell.exe` 并区分 7+ 与 5.1 形态，不通过拉起外部 Shell 查版本拖慢启动；不提供环境变量或配置覆盖路径以保持配置面极简。
- **取舍 3（将 `CloseResources` 拆出由 `sdk.App.Close` 编排收尾）**：停运 Run、关 `SessionLog` 与清理本次新建空会话都依赖 SQLite 仍处于打开态，拆出资源关闭步骤可保证严格收尾顺序且不把空会话追踪耦合进 `bootstrap`。
