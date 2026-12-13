---
id: design-frontend-foundation
layer: module
access: read-only
covers: [REQ-EXEC-02, REQ-MODEL-01, REQ-MODEL-02, REQ-TOOL-01, REQ-UI-01, REQ-UI-02, REQ-UI-03, NFR-03, NFR-05]
depends: [contract-error-protocol, contract-events, contract-history-jsonl, contract-validation, design-wails]
read_when: 开发或修改前端挂载外壳、Wails 3 生成绑定错误归约、编译期穷尽错误码表、静态事件按会话路由订阅、焦点隔离 Overlay、AsyncStateView 或双主题与零 !important 样式基座时读取。
---

# 前端底座与 UI 基础设施（`frontend/foundation`）设计

## 1. 职责与非职责

- **负责**：
  - 提供桌面前端应用挂载与兜底外壳（`app/`）：确定性样式加载入口、React 19.2 `createRoot` 挂载、顶层渲染错误边界 `WorkspaceErrorBoundary`，以及挂载根工作区外壳。
  - 作为前端与 Wails 3 生成绑定的唯一数据边界（`api/`）：直接导入并复用 `wails3 generate bindings -ts -i -d ../frontend/bindings` 自动生成的强类型服务函数、模型接口与注册事件类型（严禁手拼 `Call.ByName`/`Call.Call` 字符串或手抄平行 DTO）；提供保留 `CancellablePromise<T>` 取消链路的 `RuntimeError.cause` 错误归约入口、编译期穷尽错误码本地化渲染表，以及基于单一静态事件 `"praxis:session_event"` 按 `sessionId` 引用计数路由的事件订阅中心。
  - 提供跨特性共享的纯错误辅助原语（`shared/`）与业务无关的通用 UI 原子组件（`components/ui/`）：完整 `#root` 背景 `inert` 与嵌套栈焦点隔离的 `Overlay`、严格区分“加载中 / 真实为空 / 加载失败+就地重试”的 `AsyncStateView`、基于 `useEffectEvent` 稳定计时的 `Toast`。
  - 定义全局双主题设计令牌、容器布局骨架、层叠顺序令牌与零 CSS `!important` 的可继承减少动效规则（`styles/`），配合页面首帧前主题同步脚本杜绝启动闪白/闪黑。
- **不负责**：
  - `api/`、`shared/`、`components/ui/` 与 `styles/` 严禁反向依赖任何 `features/**` 业务模块，不持有会话状态仓库、项目目录或工作区页签编排（归属 `design-frontend-workspace`、`design-frontend-session` 与 `design-frontend-agent`）。
  - 仅在 UI 层提供交互防呆，不承担 `contract-validation` B1 安全入参校验（唯一收口在 `backend/sdk`），不提供配置编辑写回或运行期热重载接口。
  - 严禁依赖错误文案做程序分支或向用户展示原始密钥、配置正文与上游第三方响应原文。

## 2. 对外接口

### 构造与装配依赖

- `main.tsx` -> `<App />`（组合根）
  - 启动顺序：`index.html` 首帧内联脚本写入 `<html data-theme>` -> `main.tsx` 按 `global.css -> theme-dark.css` 顺序加载基础令牌并经 `createRoot(#root)` 挂载 `<App />` -> `<App />` 加载 `workspace.css` 并在 `<WorkspaceErrorBoundary>` 内挂载工作区根组件；`features/**` 严禁反向导入 `app/`。
- 应用级 `QueryClientProvider` 注入唯一的 TanStack Query v5 客户端。查询和变更采用 `networkMode: always`，关闭自动重试、聚焦与重连刷新；默认 `staleTime: Infinity`，业务通过显式失效或事件更新。缓存只驻留内存。
- `api/` 模块级事件路由管理器与 Wails 绑定适配层：直接导入 `frontend/bindings/` 自动生成的绑定函数、模型接口与事件声明，以及 `@wailsio/runtime`（`Events.On`、`CancellablePromise`、`Call.RuntimeError`），对外通过 `frontend/src/api/index.ts` 统一导出。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `WorkspaceErrorBoundary` | `render(): ReactNode` | 顶层 React Class 错误边界，捕获未处理渲染异常并呈现含安全重载入口的降级视图，不向普通界面泄露底层堆栈 |
| `api/bindings` | `callBinding<T, R = T>(call: () => CancellablePromise<T>, transform?: (value: T) => R): CancellablePromise<R>` | Wails 3 生成绑定唯一调用包装出口：直接透传 `CancellablePromise` 的 `.cancel()` 至 Go 请求级 `ctx`，并将 `RuntimeError.cause`、解码变换异常或传输/框架 reject 统一归一为 `AppError`（不以 `System.IsDesktop()` 一刀切短路） |
| `api/bindings` | `withSignal<T>(signal: AbortSignal, request: CancellablePromise<T>): Promise<T>` | 将查询取消转发至 Wails，并在请求结束时移除监听；已接纳写操作不因视图卸载而重放或撤销 |
| `api/bindings` | `normalizeBindingError(error: unknown): AppError` | 从 Wails 3 `RuntimeError.cause` 解析受控 `{ code, params? }`；将 `ReferenceError`归一为 `binding_unavailable`，其他未知错归一为 `generic.internal_error` |
| `api/errors` | `formatRpcFailure(failure: Failure): string` | 基于编译期穷尽 `Record<RpcErrorCode, Formatter>` 渲染组 A+B 全部 20 个错误码与受控白名单 `params` 的中文可行动文案 |
| `api/errors` | `formatRunFailure(failure: Failure): string` | 基于编译期穷尽 `Record<RunErrorCode, Formatter>` 渲染组 C 全部 9 个 Run 终态与模型尝试失败码文案 |
| `api/errors` | `formatToolFailure(failure: Failure): string` | 基于编译期穷尽 `Record<ToolErrorCode, Formatter>` 渲染组 D 全部 8 个工具回执失败码文案 |
| `api/errors` | `formatFailure(failure: Failure): string` | 按组 A+B / C / D 统一分派错误码文案渲染；遇到未知扩展码时回退安全兜底文案，绝不透传未知原文 |
| `api/events` | `subscribeSessionEvents(projectId: string, sessionId: string, listener: SessionEventListener): () => void` | 一个静态通道，按全局唯一 sessionId 路由并匹配 projectId |
| `api/events` | `subscribeTitles(listener: SessionEventListener): () => void` | 复用该通道，仅转发标题给目录，不依赖打开页签 |
| `api/projects` | `listProjects(after?: PageCursor): CancellablePromise<ProjectList>` | 对应 ProjectBindings.ListProjects；按页取项目和可隔离异常 |
| `api/projects` | `createProject(req: CreateProjectRequest): CancellablePromise<Project>` | 调用生成的 `ProjectBindings.CreateProject` 注册本地项目目录并返回新项目 |
| `api/projects` | `getProject(projectId: string): CancellablePromise<Project>` | 调用生成的 `ProjectBindings.GetProject` 查询单个项目元数据 |
| `api/projects` | `updateProject(projectId: string, req: UpdateProjectRequest): CancellablePromise<Project>` | 调用生成的 `ProjectBindings.UpdateProject` 仅更新项目名称与 `active`/`archived` 状态（不传 `path`） |
| `api/projects` | `deleteProject(projectId: string): CancellablePromise<void>` | 有注册会话时由 SDK 拒绝；仅在无会话时清理关联数据 |
| `api/projects` | `pickProjectDirectory(): CancellablePromise<string>` | 调用生成的 `ProjectBindings.PickProjectDirectory` 唤起系统原生目录选择器；取消返回空字符串 |
| `api/projects` | `createSession(projectId: string, title?: string): CancellablePromise<Session>` | 调用生成的 `ProjectBindings.CreateSession` 在 `active` 项目下新建会话 |
| `api/projects` | `listSessions(projectId: string, after?: PageCursor): CancellablePromise<SessionList>` | 项目内会话元数据页 |
| `api/projects` | `renameSession(projectId: string, sessionId: string, expectedTitle: string, title: string): CancellablePromise<void>` | 调用 ProjectBindings.RenameSession，事件提供标题与时间 |
| `api/projects` | `setSessionApprovalMode(projectId: string, sessionId: string, mode: ApprovalMode \| null): CancellablePromise<void>` | 调用 ProjectBindings.SetSessionApprovalMode，事件提供生效值 |
| `api/projects` | `deleteSession(projectId: string, sessionId: string): CancellablePromise<void>` | 调用生成的 `ProjectBindings.DeleteSession` 停运并彻底删除目标会话 |
| `api/sessions` | `searchSessions(query: string, after?: PageCursor): CancellablePromise<SessionList>` | SessionBindings.SearchSessions 返回带双坐标的目录页 |
| `api/sessions` | `openSession(projectId: string, sessionId: string): CancellablePromise<OpenedSession>` | 调用生成的 `SessionBindings.OpenSession` 显式冷开，重复打开返回冲突，返回主历史首屏、子代理轻量名册、全量统计与有效审批状态 |
| `api/sessions` | `closeSession(projectId: string, sessionId: string): CancellablePromise<void>` | 调用生成的 `SessionBindings.CloseSession` 停运活动任务、刷盘并释放后端会话句柄 |
| `api/agents` | `readHistoryPage(projectId: string, sessionId: string, agentId: string, before?: number, limit?: number): CancellablePromise<HistoryPage>` | 调用生成的 `SessionBindings.ReadHistoryPage` 按物理字节 `offset` 游标倒序分页读取主/子代理历史 |
| `api/agents` | `submitUserInput(req: SubmitUserInputRequest): CancellablePromise<SubmitResult>` | 请求含 projectId、sessionId；接纳只返回 `{ runId }` |
| `api/agents` | `compactSession(req: CompactSessionRequest): CancellablePromise<CompactResult>` | 调用生成的 `RunBindings.CompactSession` 在空闲会话中主动压缩主代理上下文并保留取消链路 |
| `api/agents` | `stopRun(projectId: string, sessionId: string, agentId: string, runId: string): CancellablePromise<void>` | 调用生成的 `RunBindings.StopRun` 按精确归属取消提交、活动主 Run 或指定子代理 |
| `api/agents` | `resolveApproval(decision: ApprovalDecision): CancellablePromise<void>` | 调用生成的 `RunBindings.ResolveApproval` 携带项目、会话坐标，提交主代理单次人工批准或拒绝裁决 |
| `api/models` | `getRuntimeCatalog(): CancellablePromise<RuntimeCatalog>` | 调用生成的 `ModelBindings.GetRuntimeCatalog` 读取启动期只读模型分组目录与全局默认审批模式；若启动失败则经 `callBinding` 抛出结构化 `startupError` |
| `api/commands` | `revealSessionMainLog(projectId: string, sessionId: string): CancellablePromise<void>` | 调用生成的 `SystemBindings.RevealSessionMainLog` 在系统文件管理器中定位会话主日志文件 |
| `api/commands` | `revealPath(projectId: string, sessionId: string, path: string): CancellablePromise<void>` | 调用生成的 `SystemBindings.RevealPath` 在系统文件管理器中定位经后端核验归属当前会话项目目录或输出转存目录的文件 |
| `api/commands` | `openExternalURL(rawUrl: string): CancellablePromise<void>` | 直接经 `callBinding` 调用生成的 `SystemBindings.OpenExternalURL`，由后端权威校验 `http:` / `https:` 协议后交由系统浏览器安全打开 |
| `shared/errors` | `isAppError(error: unknown): error is AppError` | 类型守卫，统一判断捕获对象是否为受控结构化 `AppError` |
| `shared/errors` | `hasErrorCode(error: unknown, code: ErrorCode): boolean` | 唯一推荐的程序分支错误判别函数，杜绝基于错误文案的条件判断 |
| `shared/errors` | `toAppError(error: unknown): AppError` | 将任意未知异常安全归一为 `AppError`（未知错映射为 `generic.internal_error`），不泄露底层文本 |
| `components/ui` | `Overlay(props: OverlayProps): ReactPortal \| null` | 挂载至 `#overlay-root` 的模态弹窗与窄窗抽屉隔离容器，管理嵌套栈、`#root` `inert`、焦点陷阱、滚动锁与关闭恢复焦点 |
| `components/ui` | `AsyncStateView(props: AsyncStateViewProps): ReactNode` | 统一呈现 `loading` / `empty` / `error`（带就地重试）/ `ready` 四态视图，并支持保留既有内容的非破坏性刷新 |
| `components/ui` | `Toast(props: ToastProps): ReactNode` | 轻量操作反馈提示条，采用 `useEffectEvent` 稳定自动消失定时回调 |

## 3. 依赖契约

- 消费的下层端口：`backend/wails/bindings`（经 Wails 3 自动生成的 TypeScript 绑定与 `@wailsio/runtime`）、`react` / `react-dom`（`~19.2.8`）、`lucide-react`。
- 遵守的共享契约：
  - `contract-error-protocol`：Wails 3 原生 `(T, error)` + `ServiceOptions.MarshalError`（`RuntimeError.cause`）、全部 4 组稳定错误码、白名单 `params` 与零 `PublicMessage` 红线；
  - `contract-events`：静态注册事件 `"praxis:session_event"`（含 `projectId`、`sessionId`）与全部 21 种业务事件 JSON 形状（含过滤 `reasoning_state` 约定）；
  - `contract-history-jsonl`：前端消费的 `HistoryEntry`、`Usage`、`UsageTotals`、`RunStats`、`AgentTotals` 与物理 `offset` 类型定义；
  - `contract-validation`：前端仅做 UI 体验防呆，不复制后端 B1 安全校验规则。

## 4. 核心数据结构与状态不变量

- **结构化错误模型与编译期穷尽不变量（`api/errors.ts`）**：
  - `AppError` 继承 `Error`，固定携带 `code: ErrorCode`、`params?: Readonly<Record<string, unknown>>` 与本地化渲染后的 `message: string`；
  - 组 A+B（20 码）、组 C（9 码）、组 D（8 码）分别定义为独立 TypeScript 字符串联合类型并绑定 `Record<Code, FailureFormatter>` 映射表，确保契约增删任意错误码时 TypeScript 编译即强制同步补齐文案，零运行时遗漏；
  - 文案只消费 `contract-error-protocol` 中每码独立的白名单。仅 `input.rejected` 允许 `params.message` 作为纯文本展示；缺失或无效时显示本地化拒绝提示，禁止 Markdown、HTML 和按文案分支。配置或存储故障提示受影响路径与处理方式。
- **静态事件通道按会话路由不变量（`api/events.ts`）**：
  - 直接从生成的 `SessionEventEnvelope` 和 `SessionEventPayloads` 派生事件联合。自定义 JSON 的 `data` 在桥接入口仅做最小动态对象守卫与按 `kind` 的路由坐标收窄（直接消费 Go 强类型值结构体字段），历史条目解码复用 `decodeEntry`（缺必要结构时抛出受控 `AppError('execution_contract_error')`）；其中 `history_appended` 仅要求 `agentId` 必填并允许省略 `runId`（承接空闲主动压缩独立 `summary` 的实时推送），其余 Run/Turn 级事件仍严格要求 `agentId` 与 `runId`；业务层不另写同构 DTO。
  - 全局仅一条 `Events.On("praxis:session_event", ...)`，首位监听创建，最后一个页签及目录监听均退出后才注销。按 sessionId 路由并核对 projectId；标题同时通知独立目录订阅。全局回调以局部 `try/catch` 隔离 `decodeEvent` 与监听器异常并按 `{ kind, code }` 脱敏记录，遍历快照派发、退订幂等。
- **焦点隔离与嵌套模态栈不变量（`components/ui/Overlay.tsx`）**：
  - 模块级维护打开层栈 `openOverlays: Set<HTMLElement>`，全部挂载至独立于 `#root` 的 `#overlay-root`；
  - 首层打开时缓存原始 `body.style.overflow` 并设 `hidden`，同时对 `#root` 设置 `inert = true` 与 `aria-hidden = 'true'`，彻底阻断背景鼠标点击、键盘焦点与辅助技术穿透；
  - 嵌套打开时（如窄窗抽屉内打开二次确认弹窗），按 DOM 栈顺序将所有非最顶层浮层置为 `inert = true`，仅最顶层处理 `Escape`、遮罩 `onMouseDown` 关闭及 `Tab`/`Shift+Tab` 闭环循环；
  - 打开前捕获 `previousActiveElement`；单层卸载时若仍有下层浮层则恢复下层交互并将焦点回落至下层，最后一层关闭后才释放 `#root` 的 `inert`/`aria-hidden` 与 `body` 滚动锁并调用 `previousActiveElement.focus({ preventScroll: true })`。
- **三态异步视图不变量（`components/ui/AsyncStateView.tsx`）**：
  - 显式区分 `loading`（`role="status" aria-busy="true"`）、`empty`（真实空数据集与引导动作）、`error`（`role="alert"` + 格式化原因 + 就地重试按钮）与 `ready`；
  - 严禁在 `error` 态下退化为 `empty` 占位；当存在已加载内容且处于后台刷新（`refreshing`）时保持 `ready` 子树挂载不销毁，避免重置滚动位置与输入草稿。
- **双主题、层叠顺序与零 `!important` 动效不变量（`styles/`）**：
  - `global.css` 定义亮色基线令牌，`theme-dark.css` 在 `:root[data-theme='dark']` 下成对覆写全部表面、文字、语义与“永远比阅读面暗一层”的仪器域令牌；组件样式禁止出现 `[data-theme=...]` 主题分支与裸色值；
  - 所有层叠层级统一消费 `--z-base` / `--z-raised` / `--z-popover` / `--z-sticky` / `--z-modal`，容器遵循 `Shell -> Region -> Scroll -> Page -> Module` 滚动单一所有权；
  - `workspace.css` 严守确定性引入顺序（`base -> layout -> navigation -> common -> features -> dialogs -> theme -> responsive`）；全 `frontend/` 严禁 CSS `!important`，`prefers-reduced-motion: reduce` 通过 `:root` 覆写可继承动效令牌（`--motion-duration: 0.01ms`、`--motion-duration-emphasized: 0.01ms`、`--motion-duration-spinner: 0.01ms`、`--motion-iteration-count: 1`）与受控选择器平滑降级。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 启动首帧：`index.html` 同步读 `localStorage` 偏好（`light`/`dark`/`system`）设 `<html data-theme>` -> `main.tsx` 挂 React 树 -> `App` 挂 `WorkspaceErrorBoundary` 与工作区 -> `api` 解包 `getRuntimeCatalog` 与目录数据。
  - 绑定调用：`业务 Hook -> api/* -> callBinding -> frontend/bindings/ 自动生成绑定（CancellablePromise<T>） -> 返回强类型数据或从 RuntimeError.cause 归约为 AppError`。
  - 模态交互：`触发器点击 -> Overlay 挂载至 #overlay-root -> 锁定 #root inert 与滚动 -> 焦点移入顶层首个控件 -> Escape/确认/遮罩关闭 -> 释放锁并恢复原焦点`。
- **并发与异步边界**：
  - React 19 Strict Mode 双次挂载/卸载下，`subscribeSessionEvents` 的引用计数与 `Overlay` 的栈计数均严格对称增减，不泄露 Wails 通道或残留 `#root` 的 `inert` 锁死；
  - `Toast` 自动关闭定时器通过 `useEffectEvent` 读取最新 `onDismiss`，不因父组件重渲染重置倒计时。
- **失败与异常边界**：
  - 后端启动配置损坏（`configuration.read_failed` / `configuration.invalid`）时，`getRuntimeCatalog` 经 `callBinding` 从 `RuntimeError.cause` 抛出带 `path`/`field`/`reason` 的 `AppError` 交由工作区呈现启动修复引导，不陷入无限重试或空白崩溃；
  - Wails 桥接不可用、序列化异常或前端未捕获异常：前者在 `bindings.ts` 归约为 `binding_unavailable` / `generic.internal_error`（不以 `System.IsDesktop()` 一刀切短路传输层），后者由 `WorkspaceErrorBoundary` 兜底展示恢复界面。

## 6. 代码落点

- 根路径：`frontend/src/app/`、`frontend/src/api/`、`frontend/src/shared/`、`frontend/src/components/ui/`、`frontend/src/styles/`（及挂载入口 `frontend/index.html`、`frontend/src/main.tsx`；具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（直接消费 `wails3 generate bindings -ts -i` 生成产物，并在 `api/bindings.ts` 收口 `RuntimeError.cause` 归约与 `CancellablePromise` 透传）**：前提是后端每个 Wails 服务均显式配置 `ServiceOptions.MarshalError` 并遵守 `contract-error-protocol` 仅返回 `{ code, params? }`；收益是编译期零漂移、保留请求取消链路、彻底消除手拼 `methodName` 与平行 DTO，代价是修改 Go 绑定签名后须同步执行 `wails3 generate bindings` 刷新 `frontend/bindings/`。
- **取舍 2（以 `#root` 整体 `inert` + `Overlay` 栈计数替代散落在各业务组件的 `modalOpen` 布尔透传）**：业务层无需为每个横幅或侧栏手工传递 `inert={modalOpen}`，从根上消除窄窗抽屉与嵌套确认弹窗的焦点逃逸漏洞；前提是所有常驻界面与错误提示均位于 `#root` 内，且全部模态浮层统一经 `Overlay` 挂载至 `#overlay-root`。
- **取舍 3（以确定性样式入口顺序与可继承动效令牌实现减少动效，彻底禁止 `!important`）**：避免样式优先级军备竞赛与第三方/响应式覆盖失控，前提是各特性样式严格遵守 `workspace.css` 层叠顺序并消费全局 motion token 而非写死过渡时长。
