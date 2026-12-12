---
id: design-frontend-session
layer: module
access: read-only
covers: [REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-TOOL-03, REQ-COLLAB-02, REQ-COLLAB-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-UI-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, design-frontend-foundation]
read_when: 开发或修改多会话隔离 sessionStore、20 种业务事件纯归约、即时 runId 提交、offset 去重绝对排序、run_exited_uncommitted 收敛或按 Run 停止控制时读取。
---

# 前端会话状态仓库、事件纯归约与 Run 控制（`frontend/session`）设计

## 1. 职责与非职责

- **负责**：
  - 提供多会话完全隔离的内存状态仓库 `SessionStore`（`features/session/`）：按 `sessionId` 独立持有会话元数据、有效审批状态、输入草稿、模型与推理选择、主/子 Agent 名册与运行态、全量统计双轨（`baseTotal + activeRunProgress`）、按物理 `offset` 归并的历史页、仅主代理的待审批队列、未确认落盘退出态 `uncommittedExit` 以及高频流式草稿；通过“低频数据通道 / 高频流式通道”双轨订阅彻底隔离渲染热点。
  - 实现覆盖 `contract-events` 全部 20 种业务事件的无副作用纯归约器 `applySessionEvent`、物理 `offset` 去重绝对排序原语，以及冷加载“先订阅后开会话”期间的事件缓冲重放机制。
  - 提供会话目录检索（`useSessionCatalog`）、单会话加载与订阅（`useSessionData`）、会话生命周期命令（`useSessionCommands`：新建、条件改名、审批覆盖切换、关闭与删除）及基于 `AsyncStateView` 的会话外壳与空态（`SessionPanel`、`SessionEmptyState`）。
  - 提供任务提交与停止控制（`features/run/`）：`useRunSubmission` 负责 UI 防呆、防连点、提交成功即时采纳 `runId` 消除提交空窗以及忙态/失败 100% 保留草稿；`useRunControl` 负责按 `(sessionId, agentId, runId)` 精确发起主停或独立停子；`streaming.ts` 负责纯不可变流式增量拼接。
- **不负责**：
  - 不依赖 `features/workspace/`、`features/project/` 或 `features/agent/`（严禁循环依赖），不承担多页签切换容器、左侧项目树或窄窗抽屉编排（归属 `design-frontend-workspace`）。
  - 不承担对话滚动锚点保活、工具调用/结果视觉配对、补丁 Diff 渲染、审批弹窗 UI、子代理面板布局或 Token 展示格式化（全部归属 `design-frontend-agent`）。
  - 不做忙时任务排队、单工具粒度停止或子代理审批状态维护（系统级非目标）。

## 2. 对外接口

### 构造与装配依赖

- `createSessionStore(sessionId: string): SessionStore`
  - 每个已打开会话页签独占 1 个仓库实例，仅消费 `design-frontend-foundation` 导出的纯类型与错误原语；不持有 DOM 引用，不直接调用 Wails 绑定（所有网络/RPC I/O 由 `useSessionData`、`useSessionCommands`、`useRunSubmission`、`useRunControl` 驱动并调用仓库动作方法）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `sessionStore` | `createSessionStore(sessionId: string): SessionStore` | 创建绑定单个 `sessionId` 的隔离内存状态仓库，对外暴露读写动作与双通道订阅 |
| `SessionStore` | `getData(): SessionData` | 读取低频业务状态快照（元数据、名册、历史、统计、审批、草稿、模型选择），供 `useSyncExternalStore` 消费 |
| `SessionStore` | `subscribeData(listener: () => void): () => void` | 订阅低频业务数据变更，绝不因 `text_delta` / `thinking_delta` 等高频流增量触发通知 |
| `SessionStore` | `getOutput(): SessionOutput` | 读取当前会话各 Agent 的瞬态流式输出映射 `streamingOutputs` |
| `SessionStore` | `subscribeOutput(listener: () => void): () => void` | 仅由对话流展示组件订阅高频流增量，隔绝外壳与侧栏重渲染 |
| `SessionStore` | `beginLoad(): void` | 标记进入冷加载态并开启实时事件缓冲队列，配合“先订后开”防止加载空窗丢事件 |
| `SessionStore` | `initialize(opened: OpenedSession): void` | 装载 `openSession` 首屏快照（主历史首屏、全部子代理轻量名册与全量 `baseTotal`），按序重放缓冲事件并清空缓冲 |
| `SessionStore` | `failLoad(error: AppError): void` | 记录会话打开失败（含 `storage.corrupted` / `storage.incompatible_version`），清空缓冲并保留就地重试能力 |
| `SessionStore` | `receive(event: SessionEvent): void` | 消费按 `sessionId` 路由投递的业务事件：未初始化前压入缓冲，初始化后经 `applySessionEvent` 纯归约并仅在对应切片引用变化时通知对应订阅通道 |
| `SessionStore` | `acceptRunStart(agentId: string, runId: string, startedAt: string): void` | 提交回执到达时即时采纳 `runId`，立即切入 `executing` 态、清除旧 `uncommittedExit` 并防止先于 `run_started` 到达的事件被误丢弃 |
| `SessionStore` | `mergeHistoryPage(agentId: string, page: HistoryPage): void` | 将 `readHistoryPage` 返回的历史页按物理 `offset` 去重绝对升序并入目标 Agent 的 `historyByAgentId[agentId]`（`AgentHistory`），更新 `hasMore`/`nextCursor` 与 `loaded = true` |
| `SessionStore` | `setAgentHistoryState(agentId: string, patch: AgentHistoryStatePatch): void` | 更新单 Agent 历史容器 `AgentHistory` 的加载态与局部失败错误，不破坏既有已加载历史条目且不触碰 `agentsById` |
| `SessionStore` | `selectAgent(agentId: string): void` | 切换当前查看的主/子代理；切离已结束子代理时直接从 `historyByAgentId` 回收其 `AgentHistory` 容器，保留 `agentsById` 中的身份、终态与完整 `stats.baseTotal` |
| `SessionStore` | `setDraft(text: string): void` | 独立保存本会话输入框草稿，切页签、刷新或提交失败时不丢失 |
| `SessionStore` | `setModelSelection(choice: ModelChoice \| null): void` | 独立保存本会话所选 Provider、模型与推理档位，仅作用于下次提交 |
| `SessionStore` | `setApprovalResolving(runId: string, callId: string, resolving: boolean, error?: AppError): void` | 更新主代理单条待审批卡的提交中防连点状态或裁决失败错误 |
| `applySessionEvent` | `applySessionEvent(sessionId: string, data: SessionData, output: SessionOutput, event: SessionEvent): SessionReduceResult` | 无副作用纯函数，完整归约全部 20 种业务事件并返回新不可变 `{ data, output }` |
| `applySessionEvent` | `mergeHistoryEntriesByOffset(existing: readonly HistoryEntry[], incoming: readonly HistoryEntry[]): HistoryEntry[]` | 以物理字节偏移 `offset` 为唯一键去重并严格按升序排序，消除跨源重复与时间戳并列乱序 |
| `streaming` | `reduceStreamingTurn(current: AgentStreamingOutput \| undefined, event: StreamingEvent): AgentStreamingOutput \| undefined` | 纯不可变函数，按 `turnId` 拼接正文、思考增量与流式工具调用/开始/结果状态 |
| `useSessionCatalog` | `useSessionCatalog(): SessionCatalogController` | 加载并跨项目检索会话元数据（支持关键字与 ID 直达），通过请求代次 ref 丢弃过期响应 |
| `useSessionData` | `useSessionData(sessionId: string): SessionDataController` | 编排单会话“先订阅会话事件 -> 再 `openSession` -> 失败就地重试 -> 卸载退订”完整生命周期 |
| `useSessionCommands` | `useSessionCommands(deps: SessionCommandDeps): SessionCommands` | 封装会话新建、带 `expectedTitle` 条件改名、审批覆盖切换/继承、确认关闭与删除命令及忙碌态 |
| `useRunSubmission` | `useRunSubmission(store: SessionStore, options: RunSubmissionOptions): RunSubmissionController` | 执行 UI 防呆检查、提交中互斥锁、调用 `submitUserInput` 并即时 `acceptRunStart`、成功清草稿、失败（含忙态）100% 保草稿 |
| `useRunControl` | `useRunControl(sessionId: string): RunControlController` | 按 `(agentId, runId)` 发起 `stopRun` 并维护单 Agent 维度的 `stopping` 防连点标记 |
| `SessionPanel` | `SessionPanel(props: SessionPanelProps): ReactNode` | 会话视图外壳，经 `AsyncStateView` 区分加载中、空工作区引导（`SessionEmptyState`）、打开失败重试与已打开内容 |

## 3. 依赖契约

- 消费的下层端口：`design-frontend-foundation`（`api/sessions`、`api/agents`、`api/projects`、`api/events`、`shared/errors`、`components/ui/AsyncStateView`）。
- 遵守的共享契约：
  - `contract-events`：静态注册事件 `"praxis:session_event"`（按 `sessionId` 路由）20 种业务事件完整字段与防乱序不变量；
  - `contract-history-jsonl`：物理 `offset` 稳定身份、`AgentTotals` + `RunStats` 全量前缀和口径、`run_summary` 与 5 类历史条目结构；
  - `contract-error-protocol`：严格按稳定错误码（`agent.executing`、`request.conflict`、`model.not_configured`、`project.invalid`、`storage.corrupted`、`storage.incompatible_version`、`execution_storage_error`）驱动状态分支。

## 4. 核心数据结构与状态不变量

- **多会话完全隔离不变量（`SessionData`）**：
  - 每个打开的页签拥有独立 `SessionStore`；草稿 `draft`、模型选择 `modelSelection`、有效审批状态 `approvalState`、选中代理 `selectedAgentId`、各代理历史与 `endedRuns` 全部封装在实例闭包内，严禁使用跨会话全局单例缓存。
- **单 Agent 本体与历史容器分离不变量（`SessionAgent` & `AgentHistory`）**：
  - `agentsById: Record<string, SessionAgent>` 持有名册身份、`run: AgentRunState`（`status`/`activeRunId`/`startedAt`/`lastOutcome`/`lastError`/`uncommittedExit`）与 `stats: AgentStats`（`baseTotal`/`activeRunProgress`），生命周期与整个已打开会话一致；
  - `historyByAgentId: Record<string, AgentHistory>` 独立承载按需加载的有序历史容器（`entries`/`loaded`/`hasMore`/`nextCursor`/`loading`/`error`），提供纯判定原语 `needsInitialHistoryLoad` 与 `canLoadEarlierHistory`；切离非活跃子代理或收到未选中子代理的 `subagent_released` 时直接移除其 `AgentHistory` 键回收内存，翻页与清理不触碰 `agentsById`；
  - `stats.baseTotal: AgentTotals` 保存截至最近一次已结算 `run_summary`（或冷加载探针结果）的全历史累计前缀和，`stats.activeRunProgress: RunStats` 仅在活动 Run 期间按 `model_request_ended`、`turn_ended`、`tool_result` 实时增量累加（完整保留各分项 `*Reports` 计数以区分未知与零值）；
  - `run_ended` 到达后直接以权威 `data.total` 整体替换 `stats.baseTotal` 并清零 `stats.activeRunProgress`，彻底消除翻页未完或未点开子代理导致的统计失真；
  - `run.uncommittedExit: Failure | null` 记录 `run_exited_uncommitted` 携带的 `execution_storage_error`，仅在新的有效 Run 启动时清除。
- **全部 20 种事件纯归约矩阵（`applySessionEvent`）**：
  - **分组 A 会话元数据（2 种，无 `runId` 过滤）**：`session_title_changed` 更新标题与时间；`session_approval_updated` 同步 `globalMode`、`sessionMode?` 与 `effectiveMode`。
  - **分组 B 持久化交付（1 种）**：`history_appended` 校验 `agentId` 归属后通过 `mergeHistoryEntriesByOffset` 合并条目；若条目包含 `run_summary` 同步校准 `baseTotal` 与 `lastOutcome`；仅对主代理、当前选中或活跃子代理写入正文列表，冷历史子代理维持按需加载态。
  - **分组 C Run 生命周期与状态（4 种）**：
    - `run_started`：若 `endedRuns.has(runId)` 直接忽略；否则登记 `activeRunId`、`state = 'executing'`、清空 `uncommittedExit` 与旧流式草稿；若与 `acceptRunStart` 已登记的同 `runId` 一致则幂等保留既有增量；
    - `run_ended`：将 `runId` 加入 `endedRuns`；仅当 `activeRunId === runId`（或尚无更新 Run）时清空 `activeRunId`、清除该 Run 的 `streamingOutputs` 与残余 `pendingApprovals`、刷新 `state`/`lastOutcome`/`baseTotal` 并清零 `activeRunProgress`；
    - `run_exited_uncommitted`：将 `runId` 加入 `endedRuns`；若匹配当前 `activeRunId`，立即清空 `activeRunId`、设 `state = data.state`、清除流式草稿与残余 `pendingApprovals`、设置 `uncommittedExit = data.error`，**严禁伪造 `run_ended` 或覆盖 `baseTotal`**；
    - `agent_state_changed`：严格核对 `activeRunId === runId && !endedRuns.has(runId)` 后更新 `state`（`executing` / `waiting`）。
  - **分组 D 子代理协作（2 种）**：
    - `subagent_started`：在 `agentIds`/`agentsById` 幂等登记子代理身份、`parentAgentId`、`activeRunId` 与 `initialHistory`（经 `offset` 排序，`loaded = true`）；
    - `subagent_released`：若当前未选中该子代理则清理其流式草稿并可释放历史正文数组（置 `loaded = false`，保留完整 `baseTotal` 与 `lastOutcome`，后续点选经 `readHistoryPage` 懒加载）。
  - **分组 E 运行期流式与主代理审批（11 种，全部强制 `activeRunId === runId && !endedRuns.has(runId)`）**：
    - `turn_started` / `turn_ended`：按 `turnId` 创建与闭合临时流式容器，`turn_ended` 累加 `activeRunProgress.turns`；
    - `model_request_started` / `model_request_ended`：更新实时请求阶段（`iteration`/`summary`/`risk_review`）与尝试序号（`retryCount > 0` 清除前次尝试错误提示），闭合时实时累加 `activeRunProgress.modelRequests` 与 `usage`（严格维护 `*Reports`）；
    - `text_delta` / `thinking_delta`：仅更新 `SessionOutput`（不触发 `dataListeners`）；
    - `tool_call` / `tool_started` / `tool_result`：更新流式工具卡片状态（严格依据结构化 `error` 判态），`tool_result` 递增 `activeRunProgress.toolCalls`；
    - `tool_approval_required`：**仅当 `agentId === data.primaryAgentId` 时接纳**，按 `(runId, callId)` 幂等插入主代理 `pendingApprovals`；
    - `tool_approval_resolved`：立即从 `pendingApprovals` 删除匹配 `(runId, callId)` 的审批项。
- **即时 `runId` 与防乱序不变量**：
  - `acceptRunStart` 在 `submitUserInput` RPC 返回瞬间即确立 `activeRunId`，使得先于 `run_started` 到达的 `turn_started` / `text_delta` / `history_appended` 均被正确接纳；
  - 凡命中 `endedRuns` 或 `runId !== activeRunId` 的延迟运行期事件一律静默丢弃，绝不污染新 Run。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 冷打开：`store.beginLoad()` -> `subscribeSessionEvents(sessionId, store.receive)`（单会话去重订阅）-> `openSession(sessionId)` -> `store.initialize(opened)`（装载快照并按序重放缓冲事件）。
  - 任务提交：`useRunSubmission` 校验非空与非 `submitting` -> 调用 `submitUserInput` -> 立即 `store.acceptRunStart(primaryId, res.runId, res.startedAt)` -> 清空草稿并通知对话流滚底 -> 后续 20 种事件经 `"praxis:session_event"` 按 `sessionId` 路由流式推进直至 `run_ended`。
  - 停止控制：`useRunControl.stop(agentId, runId)` 置局部 `stopping` 防连点 -> 调用 `stopRun` -> 等待后端 `run_ended`（或 `run_exited_uncommitted`）真实收口并清除 `stopping`。
- **并发与异步边界**：
  - `useSessionCatalog` 与 `useSessionData` 使用递增请求代次 ref，任何晚到的过期查询结果直接丢弃；
  - `useRunSubmission` 持同步 ref 提交锁（不延迟到 Effect），连点发送绝不触发并发重复 RPC；
  - `SessionStore` 仅在 `data !== prevData` 时通知 `dataListeners`、仅在 `output !== prevOutput` 时通知 `outputListeners`，确保高频文本流与外层状态更新零交叉。
- **失败与异常边界**：
  - `submitUserInput` 返回 `agent.executing`、`model.not_configured`、`project.invalid`、`request.conflict` 或任意错误时，完整保留 `store.draft`、解除 `submitting` 并向会话错误区抛出 `AppError`；
  - `openSession` 返回 `storage.corrupted` 或 `storage.incompatible_version` 时，经 `failLoad` 在 `SessionPanel` 明确告知数据损坏/版本不兼容且原文件未改动，不自动清空或降级为空会话；
  - `run_exited_uncommitted` 到达后立即释放前端运行态锁与审批卡片，醒目警示终态未确认落盘，用户可自行核查或重试，界面绝不永久卡在运行中；
  - `updateSession` 改名遇 `request.conflict` 时保留输入并提示标题已被更新、请刷新后重试。

## 6. 代码落点

- 根路径：`frontend/src/features/session/`、`frontend/src/features/run/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（将 `SessionStore` 拆为“低频数据通道 + 高频流式通道”双轨外部存储，而非单一 React Context/State）**：前提是桌面长对话与并行子代理会产生高频 SSE 增量；收益是文本流更新严格局限在单 Agent 对话区，避免侧栏、页签栏与总览高频重渲染卡顿。
- **取舍 2（以提交回执即时采纳 `runId` + `endedRuns` 集合替代客户端乐观假消息）**：不伪造无 `offset` 的假 `user` 消息条目（避免与真实 `history_appended` 重复或失配），既立刻进入可控的运行中状态并可随时停止，又保持对话列表 100% 忠实于后端落盘 `offset` 事实。
- **取舍 3（将 `offset` 去重排序与 `baseTotal + activeRunProgress` 原语内聚在 `features/session/`，不反向依赖 `features/agent/`）**：保证前端单向无环 DAG（`foundation <- session <- agent <- workspace`），避免历史归并与统计口径在展示层重复派生。
