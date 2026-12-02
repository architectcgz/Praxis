## 模块 8 / 12：前端 API、共享层、通用 UI 与应用外壳

已通读指定 20 个文件及审查规范，核对 `frontend/src/` 调用方、Wails 投影和 `module7.md`。生成绑定仅用于核对类型与传输形状，不计作业务消费者。本档只记录审查结论，问题尚未修复。未修改项目仓库、未新增或运行测试、未启动服务。

### `frontend/src/api/`

**`agents.ts`、`sessions.ts`、`events.ts`**

- `frontend/src/api/agents.ts:12–25,51–52`、`frontend/src/api/sessions.ts:39–54`、`frontend/src/api/events.ts:63–68` — **断言代替了运行时解包。** 分页把可空数组、请求状态和用量直接断言成应用类型；首屏快照经 `as unknown as` 只转换待审批，未转换 `history` 和 `approvalMode`；实时事件直接断言整个载荷。`sessionStore.ts:90–108,128–136` 随后直接消费数组，`ApprovalModeSelect.tsx:39–47,66–74` 直接消费枚举。让分页和首屏共用历史解码，快照、设置回执和审批模式事件共用模式解码；模型请求事件复用同一活动解码。校验只放在入站边界，保留 `nextCursor: null`、`sessionMode: null`、缺失用量与实际零值的区别；不在 store 或渲染层再补同一组判定。
- `frontend/src/api/events.ts:41–54,66–68` — **同一会话通道有两份订阅。** `features/session/useSessionData.ts:23–27` 接收全量事件，`features/workspace/useWorkspaceData.ts:97–101` 再订阅一次，只取标题。落实入站解码时不要让两条监听各解码一次。由同一通道入口将标题分发给目录和会话，保留先订阅再取快照、加载期缓冲及逐会话退订。`RequestEvent` 无包外类型读者，可私有化；请求事件种类可由同一组判别值供解码与类型守卫复用。
- `frontend/src/api/agents.ts:51–52` — **页长重复指定。** 唯一调用 `features/agent/useAgentData.ts:25–34` 只决定游标；`backend/wails/bindings/bindings_agent.go:22–31` 已把 `limit: 0` 解释为后端默认值，默认值由 `backend/internal/config/runtime.go:175` 决定。沿用模块 7 的结论：由后端拥有默认页长，不删游标或显式页长校验。

**`bindings.ts`、`index.ts`**

- `frontend/src/api/bindings.ts:22–46`、`frontend/src/api/index.ts:1–9` — 五个 `get*Binding` 只给同一个桌面检查绑定不同对象；全仓调用均在各自 API 文件。可让领域 API 直接使用同一个检查入口，不经桶文件暴露五个取绑定函数。`agents.ts:48–49` 的事件重导出可由 `index.ts` 直接指向 `events.ts`；`:9` 的四个工具类型重导出无人使用。`ModelRequestResult` 无文件外读者，`RunOutcome` 和 `RawToolApproval` 仅 API 内部用，`ApiErrorEnvelope` 仅供本文件声明返回值。收窄公开导出，**保留 `api/index.ts` 公共入口、`System.IsDesktop()` 检查及领域 API 封装**，不让 feature 直接调用生成绑定。

**`commands.ts`、`projects.ts`、`sessions.ts`、`tools.ts`**

- `frontend/src/api/commands.ts:5–12,24–32`、`frontend/src/api/projects.ts:3–14`、`frontend/src/api/sessions.ts:15–23` — 手写请求和原始审批 DTO 与 Go 定义及生成类型同形；列表包装器本身已返回生成类型，`ProjectSummary`、`SessionSummary` 又维护了一份同形声明。复用生成的请求、原始审批和列表类型，只为真正转换后的值另建类型。**保留** `commands.ts:45–55` 的审批身份投影：`features/agent/ToolApprovals.tsx:19–24` 实际传入完整审批对象，不应把展示字段随决定提交。
- `frontend/src/api/commands.ts:41–43`、`frontend/src/api/tools.ts:19–30` — **冻结参数的解码位置不一致。** 快照在 API 内解码，事件却到 `features/session/applySessionEvent.ts:38–45` 才解析；三条 `JSON.parse` 是源码重复，每次实际只走一条。统一为入站解码：解析一次，按工具名确认必要字段，再构造审批对象，不先拷贝原对象再覆盖 `name/arguments`。非法载荷不得成为可批准项，也不能只从事件回调抛出、让用户看不见后端仍在等待。保留冻结参数与原始 `tool_call.arguments` 的区别：`backend/wails/bindings/agent_events.go:22–27` 后者是模型原文，不能代替待批准内容。
- `frontend/src/api/tools.ts:7–11` → `frontend/src/features/agent/ToolApprovals.tsx:53–54` — **读取范围误标为行。** `backend/internal/tools/read_file.go:44–67,110–130` 用字节偏移 `Seek`，`limit` 也是 UTF-8 字节上限。审批显示应按字节说明，不改变后端冻结参数或读取范围检查。

**`models.ts`**

- `frontend/src/api/models.ts:17–27,34–50` — 首屏查询与配置事件重复组装同一目录；事件只做类型断言，`defaultModel` 原样放行。`backend/wails/bindings/bindings_configuration.go:23–37,49–66`、`bindings.go:74–79` 两路发送同形目录和非空数组，`defaultReasoningLevel` 是必传字符串。共用整份目录的入站解码，只在需要检查或规范化时转换，不逐字段机械复写，也不把缺失必填字符串静默变成空串。保留合法的空目录、空推理等级列表，以及 `features/workspace/useWorkspaceData.ts:80–90` 的“通知优先于迟到首屏结果”。

### `frontend/src/api/errors.ts`、`frontend/src/shared/errors.ts`

- **RPC 错误码核对通过。** `frontend/src/api/errors.ts:3–26` 的 17 个码，与 `backend/internal/errorcode/code.go:41–48` 的 7 个通用码、`backend/wails/error/errors.go:12–18` 的 5 个传输码及领域／校验层的 5 个码对应；`shared/errors.ts:21–59` 每码都有兜底。`project.invalid` 仍由 `backend/wails/validation/validation.go:117–124` 产生；`run.interrupted` 是内部取消原因，停止调用返回成功、终态另行投影，不是漏配的 RPC 码。`features/workspace/SessionWorkspace.tsx:116–118` 的“打开设置”按码分支，没有匹配错误文案。
- `frontend/src/api/errors.ts:40–61` — **不必从任意异常文本中截取首尾花括号。** `backend/wails/error/errors.go:31–45,109–115` 编码的是完整信封；当前绑定每次只返回一个 Go 错误，Wails runtime 将该消息交给 `RuntimeError`。在绑定入口识别来源并解包完整信封，验证 `code/message`，不要从剪贴板、外链等本地异常文本里猜信封。解析信封是传输解码，不是按文案分类；合法信封即使码未知，也应优先保留明确公开的说明。
- `frontend/src/shared/errors.ts:3–14,21–59`、`frontend/src/api/bindings.ts:10–14` — **同类桌面不可用错误走两套表示。** 本地异常没有 `code`，后端同类错误则带 `binding_unavailable`（`backend/wails/app.go:158–162`）。让本地错误也携带稳定码，浏览器提示可保留为明确说明。将兜底收成编译期检查覆盖的码表，去掉手工 `switch` 与独立的 `Object.values(...).includes(...)` 查找；保留未知错误的安全通用兜底。
- `frontend/src/api/events.ts:13–25` → `frontend/src/features/session/applySessionEvent.ts:100–116` — **Run 终态不是 RPC 信封，当前却把裸码当作兜底文案。** `backend/internal/entry/payload.go:70–83` 的 `execution_timeout`、`execution_storage_error` 等是另一组码，不等于 RPC 的点分码；`AgentConversation.tsx:63,182` 和 `SubagentDeck.tsx:88,571` 会显示它们。为实际到达的终态码补安全文案，先用明确公开的说明、再按码兜底。模块 6 已记后端说明的来源问题，本次不重复展开。
- `frontend/src/features/agent/output/toolPresentation.ts:126–137` — **调用方确有按文案猜分类的分支，但不在 RPC 解包器。** 超时／取消正则扫描 `content`，连命令输出也可能改变状态。优先使用现有 `timedOut`、结构化 `status` 和工具错误码（`backend/internal/tools/bash.go:93–99,132–139`、`tool.go:52–64`）；`backend/internal/engine/toolexecution/executor.go:236–245` 的 `tool_interrupted` 同时覆盖取消和超时，不能一律翻译成其中一种。旧结果缺少分类时显示一般失败或中断，正文留作说明。

### `frontend/src/components/ui/`、`frontend/src/app/`

- `frontend/src/components/ui/Overlay.tsx:34–52,74–92` — effect 已捕获 `backdrop`，焦点查询和 Tab 处理又读同一个 ref；`focusableElements()` 总返回数组，`focusable?.[0]` 的可空保护无效。可将静态选择器提到模块级、直接使用捕获节点，关闭时用仍挂载的 Overlay 登记判断焦点是否已在另一层，不再按 CSS 类扫描宿主。保留 `autoFocus` 前的触发器记录、仅顶层响应键盘和滚动锁的最后一层释放。
- `frontend/src/components/ui/Overlay.tsx:28–32,104–111` — **`aria-modal` 已声明，但工作区背景未被隔离。** 目前 `inert` 只作用于其他遮罩；`frontend/index.html:25–26` 的 `#root` 与 `#overlay-root` 是兄弟，`SessionWorkspace.tsx:110` 的局部 `inert` 也只覆盖部分弹窗下的错误横幅。由 Overlay 统一管理背景隔离和恢复，保留顶层 Tab 环、Escape、遮罩关闭及焦点恢复。四个实际调用均传入 `labelledBy/onClose/children`，没有无人传入的 Props。
- `frontend/src/app/WorkspaceErrorBoundary.tsx:21–36` — 通用渲染异常不等于配置错误，回退一律要求“检查配置”没有分类依据；配置加载错误已由 `features/workspace/useWorkspaceData.ts:85–111` 按 API 错误展示。回退只说明工作区无法渲染并提供重载，保留错误日志、`failed` 状态和 `role="alert"`。

### 跨前后端契约：待用户拍板

- **创建响应与目录字段。** `frontend/src/api/commands.ts:15–16` 返回的 `StartRunResponse` 被 `features/run/useRunSubmission.ts:38` 整体忽略；`api/projects.ts:9–21` 的创建响应只读 `projectId`（`NewProjectDialog.tsx:57–62`），列表 `state` 无读者（`projectGroups.ts:4–11`）；`api/sessions.ts:15–36` 的创建响应只读 `sessionId`（`useSessionCommands.ts:43–49`）。对应 `backend/wails/bindings/bindings_command.go:22–24,81`、`bindings_project.go:22–33,87–92`、`bindings_session.go:30–46,98–101`。确认是否收窄公开响应；不删请求身份或领域状态。
- **会话时间与审批归属。** `frontend/src/api/sessions.ts:6–29` 对应 `backend/wails/bindings/bindings_session.go:19–34,55–59`：列表 `createdAt`、详情 `createdAt/updatedAt`、审批模式响应 `sessionId` 无业务读者。`applySessionEvent.ts:31` 写详情 `updatedAt` 不是读取证据；标题事件的 `updatedAt` 仍由 `useWorkspaceData.ts:97–101 → useSessionCatalog.ts:31–36` 用于目录排序，列表 `updatedAt` 也用于展示，均应保留。
- **事件与历史字段。** `frontend/src/api/events.ts:23` 的 `parentAgentId/parentRunId/callId` 无读者；`applySessionEvent.ts:56–76` 只用名称、创建时间和消息。`api/index.ts:8` 的 `Timing.finishedAt`、`api/agents.ts:14–25` 继承的活动 `turnId`、结果 `stopReason` 同样无读者，对应 `backend/wails/bindings/agent_events.go:76–83`、`history.go:40–44,55–72`。若收窄，仅删公开投影并重新生成绑定，保留事件信封 `turnId`、历史消息 `turnId`、`requestId/historyEnd`、父子关联和磁盘停止原因。
- **单工具停止。** 复核模块 7：`backend/wails/bindings/bindings_command.go:151–166` 仍无前端调用；`api/commands.ts:15–51` 只有 Run 启停和审批决定。前端没有孤儿包装可删；是否下线仍是后端契约决议。

**确认无独立实质清理项：** `frontend/src/main.tsx`、`vite-env.d.ts`、`api/externalLinks.ts`、`components/ui/index.ts`、`components/ui/Toast.tsx`、`app/App.tsx`、`app/error-boundary.css`。外链过滤是实际打开 URL 前的边界；Toast 的 3 秒计时、Effect Event 和 cleanup 各有用途；回退样式的类均有引用。`turn_started`、`run_ending` 及三种 Turn 结束事件按已拍板决议全部保留。
