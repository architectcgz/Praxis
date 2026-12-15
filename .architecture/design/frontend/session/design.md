---
id: design-frontend-session
layer: module
access: read-only
covers: [REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-TOOL-03, REQ-COLLAB-02, REQ-COLLAB-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-UI-03]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, design-frontend-foundation]
read_when: 多页签隔离、提交回执与终态乱序、草稿确认、历史偏移去重和停止控制时读取。
---

# 前端会话缓存、事件归约与 Run 控制（`frontend/session`）设计

## 1. 职责与非职责

- **负责**：
  - 以 TanStack Query v5 的 Query Cache 作为服务端状态的唯一来源。页签使用双坐标隔离快照、代理历史、审批和实时输出；React 持有草稿、模型、选中代理等交互状态。
  - 按 `contract-events` 将 21 种业务事件分派给历史缓存、提交协调和纯归约器；先订阅再冷开，首屏装载后按序重放。
  - `useSessionCatalog` 分页检索元数据，`useSessionData` 编排冷开、关闭与订阅，`useSessionCommands` 处理新建、条件改名和删除。会话外壳使用 `AsyncStateView` 展示加载、错误与空态。
  - 区分提交、执行与停止中。只以已保存的本次用户消息确认发送；支持从点击发送起停止该次主任务。`streaming.ts` 负责不可变流增量拼接。
- **不负责**：
  - 不依赖 `features/workspace/`、`features/project/` 或 `features/agent/`（严禁循环依赖），不承担多页签切换容器、左侧项目树或窄窗抽屉编排（归属 `design-frontend-workspace`）。
  - 不承担对话滚动锚点保活、工具调用/结果视觉配对、补丁 Diff 渲染、审批弹窗 UI、子代理面板布局或 Token 展示格式化（全部归属 `design-frontend-agent`）。
  - 不做忙时任务排队、单工具粒度停止或子代理审批状态维护（系统级非目标）。

## 2. 对外接口

### 构造与装配依赖

- 页签从 `QueryClientProvider` 获取应用级客户端，所有读写均经 `design-frontend-foundation` 的强类型 API。内存缓存不持久化到浏览器。
- `SessionAddress` 携带 `projectId` 和 `sessionId`。会话键以 `["session", projectId, sessionId]` 为前缀，快照使用 `snapshot`，历史和输出再按 `agentId` 隔离；目录使用独立键空间。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `sessionQueries` | `initializeSession(client, addr, opened): void` | 写入主代理历史第一页与会话快照 |
| `sessionQueries` | `receiveSessionEvent(client, event, selectedId): void` | 分发持久化增量，按需更新快照和单 Agent 输出 |
| `sessionQueries` | `clearSession(client, projectId, sessionId): void` | 按双坐标移除缓存与在途查询 |
| `sessionQueries` | `useSnapshot(addr: SessionAddress)` | 订阅已打开会话的快照 |
| `applySessionEvent` | `applySessionEvent(data, output, event)` | 纯归约名册、运行、统计、审批与瞬态输出 |
| `streaming` | `reduceStreamingTurn(current, event)` / `markAssistantSaved(output)` | 按任务和回合归并实时输出与定稿接管，并维护引用稳定的 `liveToolsByCallId` |
| `useSessionCatalog` | `useSessionCatalog(options: SessionCatalogOptions)` | 按项目或关键词检索元数据页 |
| `useSessionData` | `useSessionData(addr, selectedId, observe)` | 协调会话打开与关闭、订阅及冷开重放 |
| `useSessionCommands` | `useSessionCommands(deps)` | 新建、改名、删除与定位日志 |
| `useRunSubmission` | `useRunSubmission(addr, agentId, activeRunId, disabled, stop)` | 关联回执、草稿版本和终态，记录提前停止意图 |
| `useRunControl` | `useRunControl(projectId, sessionId)` | 按 Agent 与 Run 精确停止 |
| `SessionPanel` | `SessionPanel(props: SessionPanelProps): ReactNode` | 按首屏状态展示内容或局部恢复入口 |

## 3. 依赖契约

- 消费的下层端口：`design-frontend-foundation`（`api/sessions`、`api/agents`、`api/projects`、`api/events`、`shared/errors`、`components/ui/AsyncStateView`）。
- 遵守的共享契约：
  - `contract-events`：静态注册事件 `"praxis:session_event"`（按 `sessionId` 路由）21 种业务事件完整字段与防乱序不变量；
  - `contract-history-jsonl`：物理 `offset` 稳定身份、`AgentTotals` + `RunStats` 全量前缀和口径、`run_summary` 与 5 类历史条目结构；
  - `contract-error-protocol`：严格按稳定错误码（`input.rejected`、`agent.executing`、`request.conflict`、`model.not_configured`、`project.invalid`、`storage.corrupted`、`storage.incompatible_version`、`execution_storage_error`）驱动状态分支。

## 4. 核心数据结构与状态不变量

- **多会话完全隔离不变量（`SessionData`）**：
  - 查询缓存只保存已打开会话的服务端事实。草稿及版本、模型和推理选择、当前查看的代理、提交回执关联与提前停止意图属于页签本地状态。关闭或删除成功时同步移除双坐标前缀下的全部缓存和在途查询；失败保留视图。
- **单 Agent 本体与历史容器分离不变量（`SessionAgent` & `AgentHistory`）**：
  - `agentsById: Record<string, SessionAgent>` 持有名册身份、`run: AgentRunState`（`status`/`activeRunId`/`startedAt`/`lastOutcome`/`lastError`/`uncommittedExit`）与 `stats: AgentStats`（`baseTotal`/`activeRunProgress`），生命周期与整个已打开会话一致；
  - 历史分页和 `history_appended` 增量使用不同的缓存键，展示时按物理偏移去重升序归并。主代理首屏由打开响应填入；活动子代理由 `initialHistory` 初始化；切离已结束子代理或未选中时收到释放事件即移除该代理历史前缀，名册与统计保留。
  - `stats.baseTotal: AgentTotals` 保存截至最近一次已结算 `run_ended` 或带 `compaction` 的独立 `summary`（或冷加载全量扫描结果）的全历史累计，`stats.activeRunProgress: RunStats` 仅在活动 Run 期间按 `model_request_ended`、`turn_ended`、`tool_result` 实时增量累加（完整保留各分项 `*Reports` 计数以区分未知与零值）；
  - 当前任务的 `run_ended` 到达后直接以权威 `data.total` 整体替换 `stats.baseTotal` 并清零 `stats.activeRunProgress`；空闲主动压缩推送无 `runId` 且携带 `summary.compaction` 的 `history_appended` 时，按该增量累加推进对应 Agent 的 `stats.baseTotal`（保持原 `lastOutcome` 不变），彻底消除翻页未完或未点开子代理导致的统计失真；
  - `run.uncommittedExit: Failure | null` 记录 `run_exited_uncommitted` 携带的 `execution_storage_error`，仅在新的有效 Run 启动时清除。
- **全部 21 种事件纯归约矩阵（`applySessionEvent`）**：
  - **分组 A 会话元数据（2 种，无 `runId` 过滤）**：`session_title_changed` 更新标题与时间；`session_approval_updated` 同步 `globalMode`、`sessionMode?` 与 `effectiveMode`。
  - **分组 B 持久化交付（1 种）**：`history_appended` 校验归属后按 Agent 和 `offset` 去重合并，允许无 `runId` 的非 Run 历史追加（如空闲主动压缩独立 `summary`），不能要求先收到 `run_started`。只对主代理、当前选中或活跃子代理加入正文；仅在事件携带非空 `runId` 且匹配当前流式输出容器 `output.runId` 时，收到定稿 `assistant` 消息才经 `markAssistantSaved` 将正文/思考段交由历史列表接管，同时保留工具段并投影至 `liveToolsByCallId` 供历史卡片续接审批与执行进度（无 `runId` 的非 Run 追加不触碰流式输出容器）；收到携带 `summary.compaction` 的独立摘要时，依据其 `compaction` 增量推进对应 Agent 的累计统计 `stats.baseTotal`（不改动 `lastOutcome`）；`run_summary` 仅作为历史对话流内的单次执行汇总卡片，全历史 `baseTotal` 与 `lastOutcome` 统一由 `run_ended` 权威刷新。
    - 仅携带匹配本次主任务 `runId` 的用户消息确认后清除对应版本的草稿并递增 `submissionRevision`。保留此后新输入，模型失败或中断也不撤回已保存的消息。
  - **分组 C Run 生命周期与状态（5 种）**：
    - `run_not_started`：记录结束 ID，解除该次提交或停止状态，保留草稿，不产生历史、结算或次数；拒绝提示按专用白名单展示，取消与故障分别处理。
    - `run_started`：确认 executing 与服务端 startedAt，清除本轮前的未确认警示；拒绝已结束的旧任务，保留已到达的历史与同轮增量。
    - `run_ended`：将 `runId` 加入 `endedRuns`；仅当 `activeRunId === runId`（或尚无更新 Run）时清空 `activeRunId`、清除该 Run 的 `streamingOutputs` 与残余 `pendingApprovals`、刷新 `state`/`lastOutcome`/`baseTotal` 并清零 `activeRunProgress`；
    - `run_exited_uncommitted`：将 `runId` 加入 `endedRuns`；若匹配当前 `activeRunId`，立即清空 `activeRunId`、设 `state = data.state`、清除流式草稿与残余 `pendingApprovals`、设置 `uncommittedExit = data.error`，**严禁伪造 `run_ended` 或覆盖 `baseTotal`**；
    - `agent_state_changed`：严格核对 `activeRunId === runId && !endedRuns.has(runId)` 后更新 `state`（`executing` / `waiting`）。
  - **分组 D 子代理协作（2 种）**：
    - `subagent_started`：在 `agentsById` 幂等登记子代理身份、`parentAgentId`、`activeRunId` 与 `initialHistory`（经 `offset` 排序，`loaded = true`）；
    - `subagent_released`：若当前未选中该子代理则清理其流式草稿并可释放历史正文数组（置 `loaded = false`，保留完整 `baseTotal` 与 `lastOutcome`，后续点选经 `readHistoryPage` 懒加载）。
  - **分组 E 运行期流式与主代理审批（11 种，全部强制 `activeRunId === runId && !endedRuns.has(runId)`）**：
    - `turn_started` / `turn_ended`：按 `turnId` 创建与闭合临时流式容器，`turn_ended` 累加 `activeRunProgress.turns`；
    - `model_request_started` / `model_request_ended`：更新实时请求阶段（`iteration`/`summary`/`risk_review`）与尝试序号（`retryCount > 0` 清除前次尝试错误提示），闭合时实时累加 `activeRunProgress.modelRequests` 与 `usage`（严格维护 `*Reports`）；
    - `text_delta` / `thinking_delta`：仅变更对应 Agent 的 `output` 键，不写入会话快照；归并正文与思考增量时原样复用 `output.liveToolsByCallId` 引用（`===`，无活跃历史工具时恒为 `null`），将高频流式更新与历史列表渲染彻底隔离；
    - `tool_call` / `tool_started` / `tool_result`：更新流式工具卡片状态（严格依据结构化 `error` 判态），仅在影响历史卡片可见工具态时重建 `liveToolsByCallId` 引用（清理完毕后归回 `null`），`tool_result` 递增 `activeRunProgress.toolCalls`；
    - `tool_approval_required`：**仅当 `agentId === data.primaryAgentId` 时接纳**，按 `(runId, callId)` 幂等插入主代理 `pendingApprovals`；
    - `tool_approval_resolved`：立即从 `pendingApprovals` 删除匹配 `(runId, callId)` 的审批项。
- **回执和事件防乱序**：
  - 从发送起标记本地提交代次与草稿版本。回执仅给 `runId`，先到的本次主任务事件按 ID 缓冲，关联后按到达顺序消费。已确认的运行或终态不得被迟到的回执降回提交中。
  - `endedRuns` 防止旧任务复活。仅当前任务可更新瞬态、清理审批与停止标记；真实历史独立按偏移合并。子代理仍按其启动事件绑定。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 每个新页签先订阅两级身份事件，再以 `useMutation` 打开会话；在途 Promise 跨 Strict Mode 重连复用。加载期间请求关闭先等待冷开结果，再关闭并清理，禁止自动重放打开。
  - 任务提交：立即展示提交中，`submitUserInput` 携带双坐标和模型选择。RPC 成功只关联本次 `runId`；服务端用户消息事件才触发草稿确认。回执和运行开始都不代表已收到用户消息。
  - 停止：回执前暂存停止意图，不取消并丢弃回执。获知 ID 后若未结束，以 `(projectId, sessionId, agentId, runId)` 调用 `stopRun`；无论已否启动都只针对这次任务，等待三种终态之一。
  - 目录改名与审批变更分别调用 `renameSession`、`setSessionApprovalMode`，成功不从 RPC 拼装快照，按对应事件更新。
- **并发与异步边界**：
  - 项目、搜索词和 Agent 坐标进入查询键；`useInfiniteQuery` 承担分页和请求隔离，查询取消传播到 Wails。事件驱动的快照与输出只订阅、不自动重取。
  - `useRunSubmission` 持同步 ref 提交锁（不延迟到 Effect），连点发送绝不触发并发重复 RPC；
  - 只有实际变化的快照或单代理流增量写入对应查询键；结束标记随快照保留到页签关闭。
- **失败与异常边界**：
  - 确认未接纳的同步错误结束本次提交，保留草稿并展示受控提示。通信中断或取消等待不等于服务端未接纳，不能自动重发；已确认的事件优先。终态事件先于 `AfterRun` 完成，短暂的 `agent.executing` 仍按未接纳处理。
  - `openSession` 返回 `storage.corrupted` 或 `storage.incompatible_version` 时，通过打开操作的错误状态 在 `SessionPanel` 明确告知数据损坏/版本不兼容且原文件未改动，不自动清空或降级为空会话；
  - `run_exited_uncommitted` 到达后立即释放前端运行态锁与审批卡片，醒目警示终态未确认落盘，用户可自行核查或重试，界面绝不永久卡在运行中；
  - `renameSession` 改名遇 `request.conflict` 时保留输入并提示标题已被更新、请刷新后重试。

## 6. 代码落点

- 根路径：`frontend/src/features/session/`、`frontend/src/features/run/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（按数据更新频率拆键与引用隔离）**：快照、历史页、已刷盘增量和瞬态输出独立订阅，并在 `AgentStreamingOutput` 内以引用稳定的 `liveToolsByCallId` 隔离高频文本/思考增量与历史工具状态；翻页不会覆盖实时追加，文本增量既不重绘页签和目录，也不击穿历史列表的 `memo` 边界。
- **取舍 2（按事实更新）**：接纳、消息保存、正式启动和终态分别控制停止目标、草稿、计时与释放；不构造无物理偏移的假消息。
- **取舍 3（按副作用划界）**：有资源登记、提交或撤销副作用的调用走 Mutation；等待与防重复由业务动作协调。可重复读取的元数据与历史才可由查询重新获取。
