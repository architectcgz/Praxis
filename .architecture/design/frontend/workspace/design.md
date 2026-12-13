---
id: design-frontend-workspace
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-MODEL-01, REQ-UI-01, REQ-UI-02, REQ-UI-03, NFR-05]
depends: [contract-error-protocol, contract-validation, design-wails, design-frontend-foundation, design-frontend-session, design-frontend-agent]
read_when: 项目目录分页、归档区、只读打开与恢复启用、页签保活、关闭及删除确认时读取。
---

# 工作区外壳与项目管理（`frontend/workspace`）设计

## 1. 职责与非职责

- **负责**：
  - 编排桌面主工作区外壳（`features/workspace/`）：精简左侧导航导轨（仅保留真实能力入口，严禁空占位页）、顶部多页签与非破坏性刷新栏、桌面宽屏侧栏与 `<= 860px` 窄窗抽屉目录切换、浅色/深色/跟随系统三态主题偏好持久化，以及启动期配置故障引导呈现。
  - 管理多会话页签保活与安全关闭闭环：同时维护多个已打开 `SessionWorkspace` 实例（重复打开同一会话直接激活已有页签，非活动页签经 `hidden={!active}` 保活草稿、模型选择、滚动位置与后台实时订阅），关闭会话前强制经 `Overlay` 二次确认，并在会话关闭/删除与项目级联删除期间维护 `closing` / `deleting` 禁点保护。
  - 分页显示项目、归档区和会话目录。管理目录注册、改名、归档、启用与删除；提供会话改名、定位现有日志和删除入口。
  - 组合项目、会话、运行与 Agent 视图。独立订阅标题事件，按项目和会话更新可见目录及页签；未打开或已关闭的会话也能更新。
- **不负责**：
  - 不承担单会话内部状态仓库、21 种事件纯归约、即时 `runId` 采纳或停止控制（归属 `design-frontend-session`）。
  - 不承担对话流锚点保活翻页、工具配对/差异渲染、主代理审批卡、子代理面板内部视图或全量 Token 统计格式化（归属 `design-frontend-agent`）。
  - 不承担 `Overlay` 底层焦点陷阱、`AsyncStateView` 基础组件、Wails 绑定错误归约或全局主题 CSS 令牌定义（归属 `design-frontend-foundation`）。
  - 严禁提供设置页、模型配置表单或“共生推演世界”等占位入口，不承担任何 `B1` 安全校验。

## 2. 对外接口

### 构造与装配依赖

- 由 `design-frontend-foundation` 的 `App.tsx` 挂载唯一顶层组件 `<ProjectWorkspace />`；`ProjectWorkspace` 内部组合 `useProjectWorkspace`、`useWorkspaceData`、`useColorTheme`、`useProjectData`、`useSessionCatalog` 与 `SessionWorkspace`（按 `openSessionIds` 稳定 key 渲染；各页签经 `useSessionPage` 组合 `useWorkspaceCommands` 处理输入区快捷命令）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `ProjectWorkspace` | `ProjectWorkspace(): ReactNode` | 工作区根布局外壳，组装精简左导轨、桌面侧栏/窄窗 `Overlay` 抽屉、顶栏、项目概览、保活多页签区、启动配置故障引导及各类确认弹窗 |
| `WorkspaceRail` | `WorkspaceRail(props: WorkspaceRailProps): ReactNode` | 左侧精简功能导轨：仅承载目录开关（`Ctrl+K`）、新建项目与浅/深/跟随系统主题切换，无任何空占位入口 |
| `WorkspaceHeader` | `WorkspaceHeader(props: WorkspaceHeaderProps): ReactNode` | 42px 顶部一体化栏：窄窗目录入口、滚轮横滑会话页签栏（状态点、`closing` 禁用关闭键）、非破坏性目录刷新与活动会话子代理微型进度入口 |
| `SessionWorkspace` | `SessionWorkspace(props: SessionWorkspaceProps): ReactNode` | 单会话页签保活容器：以 `hidden={!active}` 保活双坐标查询订阅、草稿、模型选择与事件订阅，并组装主面板与可收起 `SubagentDeck` |
| `useProjectWorkspace` | `useProjectWorkspace(): WorkspaceController` | 工作区总编排 Hook：管理打开页签集、活动视图（会话/项目概览/空台）、窄窗抽屉开关（含弹窗开启时延迟折叠保护）、`closing`/`deleting` 集合与二次确认弹窗状态 |
| `useWorkspaceData` | `useWorkspaceData(): WorkspaceDataController` | 启动并行拉取只读 `getRuntimeCatalog`、项目列表与会话目录；区分启动配置损坏与合法空目录；提供非破坏性目录刷新不清空任何草稿 |
| `useWorkspaceCommands` | `useWorkspaceCommands(options: WorkspaceCommandOptions)` | 解析并执行会话输入区快捷命令（`/new` 新建会话、`/compact [focus]` 主动压缩上下文），维护单次命令忙态、前置模型校验（复用 `AppError('model.not_configured')`）及命令错误与通知反馈 |
| `useSessionPage` | `useSessionPage(options: SessionPageOptions): SessionPageController` | 衔接单页签的 `useSessionData`、`useAgentData`、`useRunSubmission`、`useRunControl` 与 `useWorkspaceCommands`，汇总命令/关闭忙态、以单一 `SessionOperationFeedback`（`error` / `notice` 互斥）统一持有页签写操作最新反馈，并向顶栏回传状态与标题摘要 |
| `useColorTheme` | `useColorTheme(): ColorThemeController` | 对外暴露 `{ preference, cycleTheme }`：以纯函数 updater 轮转 `light` / `dark` / `system` 偏好，由独立 `useEffect` 分别持久化至 `localStorage`、同步 `<html data-theme>` 并监听 `prefers-color-scheme` 系统变化 |
| `themePreference` | `readThemePreference(): ThemePreference` | 安全读取持久化主题偏好（缺失或存储不可用时回退 `'system'`） |
| `themePreference` | `writeThemePreference(pref: ThemePreference): void` | 持久化用户显式选择的主题偏好至 `localStorage` |
| `sessionPreference` | `readSessionViewPreference(): SessionViewPreference` | 读取桌面侧栏展开态等轻量本地视图偏好（不强行恢复上次全部已打开页签） |
| `sessionPreference` | `writeSessionViewPreference(pref: SessionViewPreference): void` | 持久化轻量工作区视图偏好 |
| `ProjectsPanel` | `ProjectsPanel(props: ProjectPanelProps): ReactNode` | 项目与会话目录面板（桌面侧栏与窄窗 `Overlay` 抽屉共用同一组件）：按领域职责分组接收 `projects`、`search`、`selection`、`display`、`projectActions` 与 `sessionActions`，含关键字/ID 跨项目搜索框、单项目损坏提示条与 `AsyncStateView` 项目树 |
| `ProjectOverview` | `ProjectOverview(props: ProjectOverviewProps): ReactNode` | 选中项目的概览视图：复用 `PaginatedSessionList` 分页展示项目会话，只读展示路径与活跃状态，提供新建会话（`archived` 禁用）、打开编辑弹窗与触发级联删除入口 |
| `NewProjectDialog` | `NewProjectDialog(props: NewProjectDialogProps): ReactNode` | 基于 `Overlay` 的新项目注册弹窗：支持 `pickProjectDirectory` 原生选目录或手填路径，失败保留表单输入并定位错误 |
| `EditProjectDialog` | `EditProjectDialog(props: EditProjectDialogProps): ReactNode` | 基于 `Overlay` 的项目编辑弹窗：修改名称与 `active`/`archived` 启停状态，路径字段严格只读不可改 |
| `SessionActions` | `SessionActions(props: SessionActionsProps): ReactNode` | 会话项锚定操作菜单：提供重命名（带 `expectedTitle`）、定位主日志（`revealSessionMainLog`）与二次确认删除，受 `closing`/`deleting` 禁用约束 |
| `sessionMenuPlacement` | `computeSessionMenuPlacement(anchor: DOMRect, viewport: ViewportSize, menuSize: Size): MenuPlacement` | 按可用视口空间计算菜单向上/向下展开与对齐方向，避免被侧栏或窗口裁切 |
| `projectGroups` | `buildProjectGroups(projects: readonly Project[], sessions: readonly Session[], query: string): ProjectGroup[]` | 纯函数：按项目最近活跃倒序分组会话、执行关键字过滤及精确会话 ID 匹配 |
| `useProjectData` | `useProjectData(): ProjectDataController` | 管理项目列表、`invalid` 异常记录清单、项目创建/编辑/级联删除请求及按 `projectId` 粒度的 `deleting` 状态追踪 |

## 3. 依赖契约

- 消费的下层端口：`design-frontend-foundation`（`api/projects`、`api/sessions`、`api/agents`、`api/models`、`api/commands`、`shared/errors`、`components/ui/{Overlay,AsyncStateView,Toast}`）、`design-frontend-session`（`SessionAddress`、`useSessionCatalog`、`useSessionData`、`useSessionCommands`、`useRunSubmission`、`useRunControl`、`SessionPanel`）、`design-frontend-agent`（`AgentSessionPanel`、`AgentTaskInput`、`SubagentDeck`、`useAgentData`、`modelUsage`）。
- 遵守的共享契约：
  - `contract-error-protocol`：按稳定码精准区分配置读取/校验错误、重复目录冲突（`request.conflict`）、项目路径非法或已归档（`project.invalid`）、关闭/删除中冲突（`request.conflict`）与目录损坏（`storage.corrupted`）；
  - `contract-validation`：仅做前端防呆（如禁用空白提交、`archived` 禁建会话、`closing`/`deleting` 禁点），真实规则与目录判重由 `backend/sdk` B1 权威把关。

## 4. 核心数据结构与状态不变量

- **多页签保活与去重不变量**：
  - `openSessions` 固定保存项目与会话双坐标，按全局唯一会话 ID 去重。重复点击激活原页签，不重新打开，不从当前目录页反推项目。
  - 所有已打开 `SessionWorkspace` 始终保留挂载在工作舞台内，仅通过 `hidden={!active}` 控制显示，保障后台页签草稿、模型选择、滚动状态与按 `sessionId` 路由的实时事件同步零中断；
  - 仅当前 `active` 页签才渲染其错误横幅与 `Toast`（且位于 `#root` 内，受 `Overlay` 的 `#root` `inert` 完整隔离）；`useSessionPage` 以单一互斥状态 `feedback`（`error` / `notice`）独占持有页签写操作反馈，将普通提交、快捷命令（`/new`、`/compact [focus]`，缺模型前置校验统一复用 `AppError('model.not_configured')`）、停止主/子代理与已加载会话关闭的失败或成功提示按到达先后吸收覆盖并清空来源槽位，在发起新页签写操作时主动清空当前反馈，确保最新操作结果始终可见；冷开加载失败 `sessionError`、历史分页失败与未确认落盘警示保持独立展示通道。
- **`closing` 与 `deleting` 交互禁点不变量**：
  - 会话关闭与删除分别展示“正在关闭”和“正在删除”，共享互斥禁点；禁止相互升级或重开。关闭等待 RPC 真实结果，不增设关闭事件或轮询。
  - 任意关联页签（含加载、空闲、关闭或删除中）均阻止项目归档、删除。前端提示先关闭，SDK 负责最终判定；项目变更中禁用冲突操作。
  - 归档区按项目状态分组，历史会话可只读打开。禁用新建、发送和修改审批；重新启用成功后更新项目状态，已打开的页签无需重建即可恢复操作。
- **窄窗抽屉与媒体查询同步不变量**：
  - `ProjectWorkspace` 使用 `window.matchMedia('(max-width: 860px)')` 与 `workspace/responsive.css` 保持完全一致的 `860px` 断点；
  - 窄窗下目录抽屉通过 `Overlay` 挂载至 `#overlay-root` 并复用同一个 `ProjectsPanel`，抽屉宽度上限 `320px` 且保留至少 `44px` 遮罩区；
  - 当窄窗抽屉内正打开会话改名或确认弹窗时，若窗口被拉宽突破 `860px`，延迟等待内层确认/编辑弹窗关闭后再切回桌面固定侧栏，避免断点切换直接卸载弹窗丢失输入草稿。
- **项目异常与启动故障**：
  - `ProjectsPanel` 按领域职责分组接收项目目录分页（`projects`）、跨项目搜索分页（`search`，与 `ProjectOverview` 共用 `PaginatedSessionList`）、当前选中（`selection`）、折叠与抽屉联动（`display`）、项目操作（`projectActions`）和会话操作（`sessionActions`）；目录空态直接依据项目目录加载完成态与有效/异常项目列表判定。
  - 个别项目记录异常单独显示，其他项目可正常翻页。整库损坏、版本不兼容或权限失败不是空目录，停止工作区初始化，提示用户自行处理，不自动重置资料。
  - 配置错误展示受控的路径、字段和修复重启指引；合法空模型目录仍可进入工作区。
- **精简导航与双主题不变量**：
  - `WorkspaceRail` 仅渲染真实可用入口，绝不保留未实现或非目标占位项；
  - `useColorTheme` 仅对外暴露 `{ preference, cycleTheme }`，状态切换 updater 保持纯函数；通过独立 `useEffect` 分别将 `light | dark | system` 偏好写入 `localStorage`、依据系统主题与当前偏好解析生效值并写入 `document.documentElement.dataset.theme` 驱动 `global.css` / `theme-dark.css` 切换。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 启动并行请求模型目录、项目及会话首个元数据页；按需续页，不预载全部项目或历史。使用搜索结果自带的项目与会话 ID 打开目标。
  - 注册/编辑项目：`点击新建 -> Overlay 弹出 NewProjectDialog -> 系统目录选择或手填 -> createProject -> 刷新项目列表并选中新项目`；编辑项目仅提交 `name` / `state`，`archived` 态即刻禁用“新建会话”。
  - 关闭：二次确认后标记 closing，调用 `closeSession(projectId, sessionId)`；完成后卸载页签、激活相邻页签，保留目录和历史。空会话仅由 SDK 正常退出时按条件清理。
  - 删除项目：提示删除范围与本地代码目录保护，二次确认后提交。仅在成功时移除项目；部分失败刷新剩余会话及归档状态并允许重试，不自动关闭关联页签。
- **并发与异步边界**：
  - 运行目录和项目详情使用 `useQuery`，项目列表、项目会话以及跨项目搜索使用独立的 `useInfiniteQuery`。写操作通过 `useMutation` 提交，显式更新或失效受影响的目录键；刷新保留当前内容和页签，不预载后续页。
  - 同一会话的“关闭页签”与“目录删除”共享 `closingSessionIds` 互斥集合，阻止同时发出冲突操作；
  - 目录元数据事件只更新标题与时间等相关字段；分页重排时刷新受影响页，不重置已打开会话。
- **失败与异常边界**：
  - 项目注册重复路径（`request.conflict`）或路径非法/非目录（`project.invalid`）时保持 `NewProjectDialog` 打开、保留表单内容并高亮具体错误；
  - 失败或停止等待时解除本次界面等待状态；取消等待不表示后端撤销。提示原因，按实际目录结果刷新或重试，不假定已删除的数据仍存在。
  - 目录加载失败时经 `AsyncStateView` 明确呈现失败态与就地重试按钮，绝不伪装为“暂无项目”。

## 6. 代码落点

- 根路径：`frontend/src/features/workspace/`、`frontend/src/features/project/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（用 `hidden={!active}` 保活多页签实例）**：前提是桌面单用户同时打开页签数量有限（通常 2–8 个）；收益是切换页签零闪烁、滚动位置与草稿天然零代码保活且页签间内存完全隔离，代价是保持较多页签时占用略多 DOM 与内存（由用户显式确认关闭回收）。
- **取舍 2（桌面侧栏与窄窗抽屉复用同一个 `ProjectsPanel` 组件并统一经 `Overlay` 挂载抽屉）**：避免维护两套项目树与搜索过滤逻辑，且免费获得 `#root` `inert` 焦点隔离与嵌套弹窗栈管理；代价是需在 `860px` 断点处处理内层弹窗开启时的延迟折叠衔接。
- **取舍 3（彻底移除界面配置页与占位入口，以结构化启动故障引导承接本地文件配置流程）**：严格对齐“本地文件是唯一配置真相源”的产品定位，降低前端表单与后端配置校验双份维护成本，前提是 `configuration.*` 错误码持续提供准确的出错文件路径与字段参数。
