---
id: design-wails
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-EXEC-02, REQ-MODEL-01, REQ-MODEL-02, REQ-TOOL-01, REQ-UI-01, REQ-UI-03, NFR-01, NFR-02]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-sdk]
read_when: 开发或修改 Wails 3 桌面宿主壳、原生 SingleInstance、窗口生命周期与启动容错、ServiceOptions.MarshalError 错误编码、静态注册事件投影或原生目录选择/文件定位时读取。
---

# Wails 3 桌面宿主适配层（`wails`）设计

## 1. 职责与非职责

- **负责**：
  - 作为 Praxis 桌面端的极薄 Wails 3 宿主壳：管理应用窗口生命周期、开启 Wails 3 原生 `SingleInstance`（满足 `NFR-01`，二次启动自动恢复并聚焦已有主窗口）、嵌入前端静态资源、装配 `backend/sdk.App` 并在 `OnShutdown` 有序执行退出收尾。
  - 提供启动容错状态：当 `sdk.Open` 因本地配置损坏（`configuration.invalid` / `configuration.read_failed`）或存储故障失败时，窗口照常打开并在 `bindings.New` 构造期将启动错误一次性预收敛为不可变脱敏 `*bindingError`，供前端清晰定位出错文件与原因，不静默闪退。
  - 将 `backend/sdk` 能力按领域映射为 5 组极薄 Wails 绑定服务：所有导出方法首个参数均显式声明 `ctx context.Context`（由 Wails 3 自动注入单次请求取消上下文并向前端隐藏），直接返回标准 Go `(T, error)` / `error`；每个服务均通过 `application.NewServiceWithOptions(..., application.ServiceOptions{ MarshalError: marshalBindingError })` 将受控 `{ code, params? }` 写入 `RuntimeError.cause`（并确保返回 `error` 的 `Error()` 仅输出安全码，零内部细节泄漏）。
  - 通过常量 `SessionEventName`（`"praxis:session_event"`）调用 `application.RegisterEvent[SessionEventEnvelope](SessionEventName)` 注册唯一静态强类型业务事件，订阅 `sdk.Subscribe` 并将 `core.Event` 投影至 `"praxis:session_event"`（剔除 `reasoning_state` 续传密文并展开扁平历史条目），供 `wails3 generate bindings -ts -i -d ../frontend/bindings` 自动生成前端强类型函数、接口与事件定义。
  - 提供桌面原生系统能力：目录选择对话框、跨平台文件管理器选中定位（`reveal_file_windows.go` / `reveal_file_other.go`）与仅放行 `http://`/`https://` 的安全外部链接打开。
- **不负责**：
  - **严禁直接依赖 `backend/internal/**`**（仅允许依赖 `backend/sdk` 与 `backend/core`，守住 `NFR-02` 跨端解耦红线）。
  - **严禁重复执行 B1 外部入参格式校验**（入参长度、UTF-8、文本裁剪与 ID 合法性唯一收口在 `backend/sdk`）。
  - 不承接任何业务状态机、会话锁、历史分页逻辑或模型协议处理；严禁向前端透传 `err.Error()`、API 密钥、`SystemPrompt`、`reasoning_state` 或内部可变对象。

## 2. 对外接口

### 构造与装配依赖

- `wails.NewApp(assets fs.FS) *App`（由 `backend/main.go` 调用，并经 `App.Run()` 启动 Wails 3 桌面循环）：
  - 装配顺序：`创建 Wails application.App（配置 SingleInstance） -> 调用 sdk.Open（失败则记录 startupError 且不中断窗口打开） -> 注册 5 组绑定服务与单会话事件桥 -> 打开最小可用尺寸主窗口 -> OnShutdown 调用 SDK 有序退出并收尾事件桥`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `wails.App` | `Run() error` | 启动 Wails 3 桌面主循环、启用原生 `SingleInstance`（`OnSecondInstanceLaunch` 聚焦主窗口）、挂载前端资源并在退出时协调 `sdk.App.Close` |
| `ProjectBindings` | `CreateProject(ctx, req) (core.Project, error)` | 注册本地目录 |
| `ProjectBindings` | `ListProjects(ctx, page) (core.ProjectList, error)` | 分页读取项目 |
| `ProjectBindings` | `GetProject(ctx, projectID) (core.Project, error)` | 单项详情 |
| `ProjectBindings` | `UpdateProject(ctx, projectID, req) (core.Project, error)` | 名称、归档或启用 |
| `ProjectBindings` | `DeleteProject(ctx, projectID) error` | 无打开会话时清理项目 |
| `ProjectBindings` | `CreateSession(ctx, projectID, title) (core.Session, error)` | 创建元数据 |
| `ProjectBindings` | `ListSessions(ctx, projectID, page) (core.SessionList, error)` | 分页查询 |
| `ProjectBindings` | `RenameSession(ctx, projectID, sessionID, expectedTitle, title) error` | 条件改名 |
| `ProjectBindings` | `SetSessionApprovalMode(ctx, projectID, sessionID, mode *core.ApprovalMode) error` | 单独修改已打开会话的审批覆盖，nil 表示继承 |
| `ProjectBindings` | `DeleteSession(ctx, projectID, sessionID) error` | 等待删除结果 |
| `ProjectBindings` | `PickProjectDirectory(ctx) (string, error)` | 唤起 Wails 3 原生系统目录选择框并返回绝对路径；用户取消返回空字符串且 `err == nil` |
| `SessionBindings` | `SearchSessions(ctx, query, page) (core.SessionList, error)` | 搜索并返回双坐标 |
| `SessionBindings` | `OpenSession(ctx, projectID, sessionID) (OpenedSession, error)` | 显式冷开并投影快照 |
| `SessionBindings` | `CloseSession(ctx, projectID, sessionID) error` | 等待关闭结果，不发关闭完成事件 |
| `SessionBindings` | `ReadHistoryPage(ctx, projectID, sessionID, agentID, before, limit) (HistoryPage, error)` | 仅已打开会话 |
| `RunBindings` | `SubmitUserInput(ctx, req) (SubmitResult, error)` | 请求含项目、会话 ID，回执仅 runId |
| `RunBindings` | `CompactSession(ctx, req) (CompactResult, error)` | 在已打开且启用项目的空闲会话中主动压缩主代理上下文，透传请求级 `ctx` 并返回 `Changed` 与前后估算 Token |
| `RunBindings` | `StopRun(ctx, projectID, sessionID, agentID, runID) error` | 精确停止提交或运行 |
| `RunBindings` | `ResolveApproval(ctx, decision) error` | 裁决含项目、会话、主代理、运行与调用身份 |
| `ModelBindings` | `GetRuntimeCatalog(ctx) (RuntimeCatalog, error)` | 返回只读模型分组目录 `ModelCatalog` 与全局默认审批模式；若存在 `startupError` 直接返回对应安全错误 |
| `SystemBindings` | `RevealSessionMainLog(ctx, projectID, sessionID string) error` | 经 `sdk.MainLogPath` 核验会话并取主日志绝对路径后，调用平台原生文件管理器高亮选中该文件 |
| `SystemBindings` | `RevealPath(ctx, projectID, sessionID, path string) error` | 经 `sdk.ResolveRevealPath(ctx, projectID, sessionID, path)` 规范化并核验目标存在（工具转存目录保持当前会话隔离）后，调用平台原生文件管理器高亮选中该文件 |
| `SystemBindings` | `OpenExternalURL(ctx, rawURL string) error` | 解析 URL 并严格校验 scheme 仅允许 `http` / `https` 后交由系统浏览器打开，拒绝 `file://`/`javascript:` 等危险协议 |
| `bindings` | `wrapBindingError(err error) error` | 接收非空后端或本地错误，收敛为脱敏 `*bindingError`，对外 Error 仅给稳定码 |
| `bindings` | `marshalBindingError(err error) []byte` | 编码受控 Failure 至 RuntimeError.cause |
| `EventBridge` | `Start()` | 由宿主启动流程单所有者调用，订阅 SDK 并投影为含 projectId、sessionId 的静态 SessionEventEnvelope |
| `EventBridge` | `Stop()` | 幂等退订并阻断后台协程继续向桌面宿主投递事件 |

## 3. 依赖契约

- 消费的下层端口：`backend/sdk`、`backend/core`、`github.com/wailsapp/wails/v3/pkg/application`。
- 遵守的共享契约：`contract-error-protocol`（Wails 3 原生 `(T, error)`、`ServiceOptions.MarshalError` 与白名单 `{ code, params? }`）、`contract-events`（静态注册事件 `"praxis:session_event"` 与 21 种业务事件 JSON 形状）、`contract-validation`（严禁平行 B1 校验红线）。

## 4. 核心数据结构与状态不变量

- **原生错误序列化与脱敏不变量（`wails/bindings/errors.go`）**：
  - 全部绑定服务注册必须显式通过 `application.NewServiceWithOptions(svc, application.ServiceOptions{ MarshalError: marshalBindingError })` 绑定同一序列化器（确保每个服务独立生效，不依赖应用级默认回退）；
  - 全部绑定方法统一以 `wrapBindingError(err)` 将非空后端或本地错误收敛为安全 `*bindingError`：直接透传源头受控 `*core.Error` 的 `Code` 与 `Params`，将 `context.DeadlineExceeded` / `context.Canceled` 归约为对应请求码，其余非 `*core.Error` 统一脱敏收口为 `generic.internal_error`；其 `Error()` 仅输出稳定 `Failure.Code`（防止 `RuntimeError.message` 泄露底层原始 `err.Error()`），其 `Failure` 由 `marshalBindingError` 编码为 JSON 写入前端 `RuntimeError.cause`；
  - 启动错误在 `bindings.New` 构造 `runtimeAccess` 时一次性预收敛为不可变 `*bindingError`；所有绑定入口先检查该预收敛错误与 `sdk.App == nil`，启动失败时直接返回已收敛的不可变安全错误（不重复转换或刷日志），不触发空指针 panic，同时前端可在界面上清晰看到具体启动错误。
- **静态注册事件信封不变量（`events.go`）**：
  - 在 `init()` 中复用同包常量 `SessionEventName`（`"praxis:session_event"`）调用 `application.RegisterEvent[SessionEventEnvelope](SessionEventName)` 注册唯一业务事件名，使 `wails3 generate bindings -ts -i -d ../frontend/bindings` 自动生成前端强类型事件定义；
  - 事件按 `contract-events` 投影两级身份并直接复用只读不可变快照指针与切片，历史事件、子代理初始历史及打开、分页快照只使用已过滤 `reasoning_state` 与去冗余 `startedAt`/`finishedAt` 的展示值；扁平投影 `HistoryEntry.Compaction` 承载空闲主动压缩独立 `summary` 的 `CompactionStats` 增量统计。
- **单次请求上下文透传不变量**：
  - 绑定首参为 Wails 注入的请求级 `ctx context.Context`。保留 `CancellablePromise`；取消已接纳的关闭或删除只停止等待，已接纳任务由 StopRun 控制。
- **跨平台原生调用安全不变量**：
  - Windows 定位文件直接消费 SDK 已规范化的绝对路径并通过 `explorer.exe /select,` 传参，绝不拼接 shell 命令或调用 `cmd /c`；非 Windows 分别使用 `open -R`（macOS）与 `xdg-open`（Linux 父目录）；
  - 外部链接打开严格校验 `url.Parse` 且 `Scheme` 仅限 `http`/`https` 且 `Host` 非空。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 启动：`main.go -> wails.NewApp(assets).Run() -> Wails SingleInstance 检查（已有实例则唤起原窗口并退出） -> sdk.Open(ctx) -> 挂接 EventBridge 与 5 组 Bindings -> 显示主窗口（最小可用宽高）`。
  - 调用：`前端 Wails 生成绑定 -> Bindings 接收请求级 ctx 并检查预收敛的启动错误与 sdk.App -> 转发 sdk.App -> 成功直接返回 T / 失败返回 wrapBindingError(err) 并由 ServiceOptions.MarshalError 写入 RuntimeError.cause`。
  - 退出：`主窗口关闭触发 OnShutdown -> sdk.App.Close(shutdownCtx) -> EventBridge.Stop() -> 进程退出`。
- **并发与锁边界**：
  - Wails 3 为每次前端绑定调用并发派发独立 goroutine；`Bindings` 无可变业务状态，仅只读持有非空 `*application.App`、可选 `*sdk.App` 与构造期预收敛的不可变 `*bindingError`，天然并发安全；
  - `EventBridge` 由包内私有构造器 `newEventBridge` 创建并由 `Bundle` 独占持有：`Start` 仅在宿主启动流程中单所有者顺序调用（先于退出钩子注册）；`Stop` 通过 `atomic.Bool.Swap` 保证幂等退订，后台回调 `handle` 通过 `atomic.Bool` 门控在停止后立即阻断向桌面宿主发送事件，全程无锁且绝不在锁内调用外部退订或 `desktop.Event.Emit`。
- **失败与异常边界**：
  - 启动期配置或存储失败不闪退，转为 `startupError` 供前端展示具体修复指引；
  - 文件定位目标不存在或系统调起失败返回 `generic.not_found` / `generic.internal_error`；非法外部 URL 返回 `invalid_request`；
  - `OnShutdown` 与 SDK 共用 30 秒总预算。超时记录阶段和错误，由桌面宿主结束进程；不跳过排空强关使用中的资源。

## 6. 代码落点

- 根路径：`backend/wails/`（及桌面入口 `backend/main.go`；具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（直接复用 Wails 3 原生 `SingleInstance`，不手写 OS 互斥锁文件）**：免去 Windows/Unix 双份系统调用维护，且二次双击可原生唤起已有主窗口，交互体验更好。
- **取舍 2（直接采用 Go 原生 `(T, error)` + `ServiceOptions.MarshalError` 并在 `wails/bindings/errors.go` 收口安全错误包装）**：生成的前端绑定原生返回 `CancellablePromise<T>` 且无需手工维护外层传输壳，前提是每个服务注册显式传入 `MarshalError` 且返回错误的 `Error()` 严格只输出安全码。
- **取舍 3（以单一静态注册事件 `"praxis:session_event"` 承载 `projectId` 与 `sessionId` 字段，而非动态拼接通道名）**：使 `wails3 generate bindings` 可自动生成前端强类型事件定义并消除手抄事件结构漂移，前端在 `api/events.ts` 经单一监听按 `sessionId` 路由，保持与会话粒度完全一致的订阅隔离。
- **取舍 4（启动配置损坏时仍打开主窗口呈现结构化 `startupError`）**：因为应用不设配置编辑表单，只有明确指出本地哪个文件、哪个字段出错，用户才能立即改好配置文件后重启恢复。
