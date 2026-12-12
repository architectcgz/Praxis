---
id: design-frontend-workspace
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-MODEL-01, REQ-UI-01, REQ-UI-02, REQ-UI-03, NFR-05]
depends: [contract-error-protocol, contract-validation, design-wails, design-frontend-foundation, design-frontend-session, design-frontend-agent]
read_when: 开发或修改工作区精简左导轨、窄窗抽屉目录、多页签保活与二次确认关闭、closing/deleting 禁点、项目创建/编辑/级联删除、单项目损坏提示或三态主题偏好时读取。
---

# 工作区外壳与项目管理（`frontend/workspace`）设计

## 1. 职责与非职责

- **负责**：
  - 编排桌面主工作区外壳（`features/workspace/`）：精简左侧导航导轨（仅保留真实能力入口，严禁空占位页）、顶部多页签与非破坏性刷新栏、桌面宽屏侧栏与 `<= 860px` 窄窗抽屉目录切换、浅色/深色/跟随系统三态主题偏好持久化，以及启动期配置故障引导呈现。
  - 管理多会话页签保活与安全关闭闭环：同时维护多个已打开 `SessionWorkspace` 实例（重复打开同一会话直接激活已有页签，非活动页签经 `hidden={!active}` 保活草稿、模型选择、滚动位置与后台实时订阅），关闭会话前强制经 `Overlay` 二次确认，并在会话关闭/删除与项目级联删除期间维护 `closing` / `deleting` 禁点保护。
  - 实现完整的本地项目管理与目录浏览交互（`features/project/`）：项目创建（原生目录选择或手填路径）、项目编辑（仅改名称与 `active`/`archived` 启停状态，路径只读不可改）、项目级联删除（明确告知不触碰用户本地代码目录）、单项目损坏隔离提示条、项目概览、按最近活跃排序的项目树、关键字与会话 ID 直达搜索，以及会话重命名/定位主日志/删除操作菜单。
  - 承担跨业务特性组合编排职责：作为唯一组合层协调 `project/`、`session/`、`run/` 与 `agent/` 之间的跨领域交互（如新建/删除会话同步页签、删除项目同步卸载旗下全部打开页签）。
- **不负责**：
  - 不承担单会话内部状态仓库、20 种事件纯归约、即时 `runId` 采纳或停止控制（归属 `design-frontend-session`）。
  - 不承担对话流锚点保活翻页、工具配对/差异渲染、主代理审批卡、子代理面板内部视图或全量 Token 统计格式化（归属 `design-frontend-agent`）。
  - 不承担 `Overlay` 底层焦点陷阱、`AsyncStateView` 基础组件、Wails 绑定错误归约或全局主题 CSS 令牌定义（归属 `design-frontend-foundation`）。
  - 严禁提供设置页、模型配置表单或“共生推演世界”等占位入口，不承担任何 `B1` 安全校验。

## 2. 对外接口

### 构造与装配依赖

- 由 `design-frontend-foundation` 的 `App.tsx` 挂载唯一顶层组件 `<ProjectWorkspace />`；`ProjectWorkspace` 内部组合 `useProjectWorkspace`、`useWorkspaceData`、`useWorkspaceCommands`、`useColorTheme`、`useProjectData`、`useSessionCatalog` 与 `SessionWorkspace`（按 `openSessionIds` 稳定 key 渲染）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `ProjectWorkspace` | `ProjectWorkspace(): ReactNode` | 工作区根布局外壳，组装精简左导轨、桌面侧栏/窄窗 `Overlay` 抽屉、顶栏、项目概览、保活多页签区、启动配置故障引导及各类确认弹窗 |
| `WorkspaceRail` | `WorkspaceRail(props: WorkspaceRailProps): ReactNode` | 左侧精简功能导轨：仅承载目录开关（`Ctrl+K`）、新建项目与浅/深/跟随系统主题切换，无任何空占位入口 |
| `WorkspaceHeader` | `WorkspaceHeader(props: WorkspaceHeaderProps): ReactNode` | 42px 顶部一体化栏：窄窗目录入口、滚轮横滑会话页签栏（状态点、`closing` 禁用关闭键）、非破坏性目录刷新与活动会话子代理微型进度入口 |
| `SessionWorkspace` | `SessionWorkspace(props: SessionWorkspaceProps): ReactNode` | 单会话页签保活容器：以 `hidden={!active}` 保活独立 `SessionStore`、草稿、模型选择与事件订阅，并组装主面板与可收起 `SubagentDeck` |
| `useProjectWorkspace` | `useProjectWorkspace(): WorkspaceController` | 工作区总编排 Hook：管理打开页签集、活动视图（会话/项目概览/空台）、窄窗抽屉开关（含弹窗开启时延迟折叠保护）、`closing`/`deleting` 集合与二次确认弹窗状态 |
| `useWorkspaceData` | `useWorkspaceData(): WorkspaceDataController` | 启动并行拉取只读 `getRuntimeCatalog`、项目列表与会话目录；区分启动配置损坏与合法空目录；提供非破坏性目录刷新不清空任何草稿 |
| `useWorkspaceCommands` | `useWorkspaceCommands(deps: WorkspaceCommandDeps): WorkspaceCommands` | 封装跨页签操作：打开/激活会话页签、经二次确认关闭会话、响应会话删除与项目级联删除卸载受影响页签、执行 `/new` 新建会话 |
| `useSessionPage` | `useSessionPage(options: SessionPageOptions): SessionPageController` | 衔接单页签的 `useSessionData`、`useAgentData`、`useRunSubmission`、`useRunControl` 与 `useSessionCommands`，向顶栏回传状态与标题摘要 |
| `useColorTheme` | `useColorTheme(): ColorThemeController` | 管理 `light` / `dark` / `system` 三态主题偏好，同步 `<html data-theme>` 并监听 `prefers-color-scheme` 系统变化 |
| `themePreference` | `readThemePreference(): ThemePreference` | 安全读取持久化主题偏好（缺失或存储不可用时回退 `'system'`） |
| `themePreference` | `writeThemePreference(pref: ThemePreference): void` | 持久化用户显式选择的主题偏好至 `localStorage` |
| `sessionPreference` | `readSessionViewPreference(): SessionViewPreference` | 读取桌面侧栏展开态等轻量本地视图偏好（不强行恢复上次全部已打开页签） |
| `sessionPreference` | `writeSessionViewPreference(pref: SessionViewPreference): void` | 持久化轻量工作区视图偏好 |
| `ProjectsPanel` | `ProjectsPanel(props: ProjectsPanelProps): ReactNode` | 项目与会话目录面板（桌面侧栏与窄窗 `Overlay` 抽屉共用同一组件），含关键字/ID 搜索框、单项目损坏提示条与 `AsyncStateView` 项目树 |
| `ProjectOverview` | `ProjectOverview(props: ProjectOverviewProps): ReactNode` | 选中项目的概览视图：只读展示路径与活跃状态、提供新建会话（`archived` 禁用）、打开编辑弹窗与触发级联删除入口 |
| `NewProjectDialog` | `NewProjectDialog(props: NewProjectDialogProps): ReactNode` | 基于 `Overlay` 的新项目注册弹窗：支持 `pickProjectDirectory` 原生选目录或手填路径，失败保留表单输入并定位错误 |
| `EditProjectDialog` | `EditProjectDialog(props: EditProjectDialogProps): ReactNode` | 基于 `Overlay` 的项目编辑弹窗：修改名称与 `active`/`archived` 启停状态，路径字段严格只读不可改 |
| `SessionActions` | `SessionActions(props: SessionActionsProps): ReactNode` | 会话项锚定操作菜单：提供重命名（带 `expectedTitle`）、定位主日志（`revealSessionMainLog`）与二次确认删除，受 `closing`/`deleting` 禁用约束 |
| `sessionMenuPlacement` | `computeSessionMenuPlacement(anchor: DOMRect, viewport: ViewportSize, menuSize: Size): MenuPlacement` | 按可用视口空间计算菜单向上/向下展开与对齐方向，避免被侧栏或窗口裁切 |
| `projectGroups` | `buildProjectGroups(projects: readonly Project[], sessions: readonly Session[], query: string): ProjectGroup[]` | 纯函数：按项目最近活跃倒序分组会话、执行关键字过滤及精确会话 ID 匹配 |
| `useProjectData` | `useProjectData(): ProjectDataController` | 管理项目列表、`invalid` 损坏项目清单、项目创建/编辑/级联删除请求及按 `projectId` 粒度的 `deleting` 状态追踪 |

## 3. 依赖契约

- 消费的下层端口：`design-frontend-foundation`（`api/projects`、`api/sessions`、`api/models`、`api/commands`、`shared/errors`、`components/ui/{Overlay,AsyncStateView,Toast}`）、`design-frontend-session`（`SessionStore`、`useSessionCatalog`、`useSessionData`、`useSessionCommands`、`useRunSubmission`、`useRunControl`、`SessionPanel`）、`design-frontend-agent`（`AgentSessionPanel`、`AgentTaskInput`、`SubagentDeck`、`useAgentData`、`modelUsage`）。
- 遵守的共享契约：
  - `contract-error-protocol`：按稳定码精准区分配置读取/校验错误、重复目录冲突（`request.conflict`）、项目路径非法或已归档（`project.invalid`）、关闭/删除中冲突（`request.conflict`）与目录损坏（`storage.corrupted`）；
  - `contract-validation`：仅做前端防呆（如禁用空白提交、`archived` 禁建会话、`closing`/`deleting` 禁点），真实规则与目录判重由 `backend/sdk` B1 权威把关。

## 4. 核心数据结构与状态不变量

- **多页签保活与去重不变量**：
  - `openSessionIds: string[]` 严禁出现重复 `sessionId`；再次打开已在页签栏中的会话时仅切换 `activeSessionId`，不重建 `SessionStore`、不重新调 `openSession`；
  - 所有已打开 `SessionWorkspace` 始终保留挂载在工作舞台内，仅通过 `hidden={!active}` 控制显示，保障后台页签草稿、模型选择、滚动状态与按 `sessionId` 路由的实时事件同步零中断；
  - 仅当前 `active` 页签才渲染其错误横幅与 `Toast`（且位于 `#root` 内，受 `Overlay` 的 `#root` `inert` 完整隔离）。
- **`closing` 与 `deleting` 交互禁点不变量**：
  - 维护 `closingSessionIds: ReadonlySet<string>` 与 `deletingProjectIds: ReadonlySet<string>`：
    - 当 `sessionId` 处于 `closingSessionIds` 时，禁用该页签关闭键、目录重开点击、改名/删除菜单及页签内提交与审批操作，与后端 `opening/open/closing` 状态机精确配合；
    - 当 `projectId` 处于 `deletingProjectIds` 时，禁用该项目编辑、新建会话、删除按钮以及该项目下全部会话的打开、切换、改名、关闭与删除操作，防止级联停运期间产生并发竞态；
  - 任何 `closing` / `deleting` 异步请求无论成功或失败均在 `finally` 中安全移除集合占位（成功时先卸载关联页签与目录项）。
- **窄窗抽屉与媒体查询同步不变量**：
  - `ProjectWorkspace` 使用 `window.matchMedia('(max-width: 860px)')` 与 `workspace/responsive.css` 保持完全一致的 `860px` 断点；
  - 窄窗下目录抽屉通过 `Overlay` 挂载至 `#overlay-root` 并复用同一个 `ProjectsPanel`，抽屉宽度上限 `320px` 且保留至少 `44px` 遮罩区；
  - 当窄窗抽屉内正打开会话改名或确认弹窗时，若窗口被拉宽突破 `860px`，延迟等待内层确认/编辑弹窗关闭后再切回桌面固定侧栏，避免断点切换直接卸载弹窗丢失输入草稿。
- **单项目损坏隔离与启动容错不变量**：
  - `listProjects` 返回的 `invalid: InvalidProjectEntry[]` 与 `projects: Project[]` 严格分离展示：正常项目照常分组渲染，损坏项目在目录显著位置逐条展示出错路径与原因，附定位/清理入口，不阻断其他正常项目；
  - 启动期 `getRuntimeCatalog` 报错（`configuration.read_failed` / `configuration.invalid` / `application.startup_failed`）时，在主舞台呈现结构化启动故障引导卡，明确列出出错配置文件路径、字段与修复重启指引；合法空模型目录（无 `error` 且 `providers.length === 0`）则正常进入工作区并在模型选择器与引导处提示配置模型。
- **精简导航与双主题不变量**：
  - `WorkspaceRail` 仅渲染真实可用入口，绝不保留未实现或非目标占位项；
  - `useColorTheme` 维护 `light | dark | system` 偏好，实际生效主题通过 `document.documentElement.dataset.theme = resolvedTheme` 驱动 `global.css` / `theme-dark.css` 切换。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 启动初始化：`并行请求 getRuntimeCatalog + listProjects + searchSessions -> 渲染目录与正常/损坏项目 -> 若存在 startupError 则在主区呈现可行动启动修复引导`。
  - 注册/编辑项目：`点击新建 -> Overlay 弹出 NewProjectDialog -> 系统目录选择或手填 -> createProject -> 刷新项目列表并选中新项目`；编辑项目仅提交 `name` / `state`，`archived` 态即刻禁用“新建会话”。
  - 安全关闭会话：`点击页签关闭键 -> Overlay 弹出二次确认（运行中醒目警示停止主/子任务但保留历史） -> 确认后标记 closing -> closeSession(sessionId) -> 成功后卸载该 SessionWorkspace 并激活相邻页签 -> 解除 closing`。
  - 级联删除项目：`点击删除项目 -> Overlay 弹出危险二次确认（明确说明删除全部会话并承诺不触碰本地代码目录） -> 确认后标记 deleting -> deleteProject(projectId) -> 成功后卸载该项目下全部已打开页签并刷新项目与会话目录 -> 解除 deleting`。
- **并发与异步边界**：
  - 非破坏性目录刷新使用请求代次 ref 防过期覆盖，且仅更新项目列表与会话元数据目录，绝不重置已打开 `SessionWorkspace` 的 `SessionStore`、输入草稿或对话滚动位置；
  - 同一会话的“关闭页签”与“目录删除”共享 `closingSessionIds` 互斥集合，阻止同时发出冲突操作；
  - 删除项目期间若用户仍停留在该项目下某个已打开页签，`deletingProjectIds` 同步向下透传禁用提交与菜单，后端级联停运完毕后前端统一关闭受影响页签。
- **失败与异常边界**：
  - 项目注册重复路径（`request.conflict`）或路径非法/非目录（`project.invalid`）时保持 `NewProjectDialog` 打开、保留表单内容并高亮具体错误；
  - 关闭会话或删除项目失败（如遇 `request.conflict` 或磁盘 I/O 失败）时保留页签/项目现状，解除 `closing`/`deleting` 锁并通过清晰错误提示告知原因与重试方式；
  - 目录加载失败时经 `AsyncStateView` 明确呈现失败态与就地重试按钮，绝不伪装为“暂无项目”。

## 6. 代码落点

- 根路径：`frontend/src/features/workspace/`、`frontend/src/features/project/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（用 `hidden={!active}` 保活多页签实例，而非切页销毁重挂载或引入全局多会话单一巨型 Store）**：前提是桌面单用户同时打开页签数量有限（通常 2–8 个）；收益是切换页签零闪烁、滚动位置与草稿天然零代码保活且页签间内存完全隔离，代价是保持较多页签时占用略多 DOM 与内存（由用户显式确认关闭回收）。
- **取舍 2（桌面侧栏与窄窗抽屉复用同一个 `ProjectsPanel` 组件并统一经 `Overlay` 挂载抽屉）**：避免维护两套项目树与搜索过滤逻辑，且免费获得 `#root` `inert` 焦点隔离与嵌套弹窗栈管理；代价是需在 `860px` 断点处处理内层弹窗开启时的延迟折叠衔接。
- **取舍 3（彻底移除界面配置页与占位入口，以结构化启动故障引导承接本地文件配置流程）**：严格对齐“本地文件是唯一配置真相源”的产品定位，降低前端表单与后端配置校验双份维护成本，前提是 `configuration.*` 错误码持续提供准确的出错文件路径与字段参数。
