---
id: design-frontend-agent
layer: module
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-EXEC-04, REQ-MODEL-02, REQ-TOOL-01, REQ-TOOL-03, REQ-COLLAB-01, REQ-COLLAB-02, REQ-COLLAB-03, REQ-HIST-01, REQ-HIST-02, REQ-HIST-03, REQ-UI-01, REQ-UI-03, NFR-04]
depends: [contract-history-jsonl, contract-error-protocol, contract-events, design-frontend-foundation, design-frontend-session]
read_when: 开发或修改 Agent 对话流锚点保活翻页、工具配对与补丁差异/字节单位呈现、主代理冻结审批卡片、纯监控懒加载 SubagentDeck、模型与审批选择器、全量未知/零值统计或耗时组件时读取。
---

# Agent 对话流、审批、工具渲染与子代理面板（`frontend/agent`）设计

## 1. 职责与非职责

- **负责**：
  - 渲染主代理与子代理对话流（`features/agent/` 与 `features/agent/output/`）：仅在对话区域局部订阅 对应代理的输出查询键，实现基于物理 `offset` 游标的**锚点保活向上翻页**、工具调用与回执配对、连续助手回复分组、5 类历史条目（`message` / `summary` / `error` / `interrupted` / `run_summary`）与未确认落盘警示渲染。
  - 提供高保真工具与协作呈现：严格依据组 D 结构化错误码渲染工具状态、`read_file` 准确区分行号范围与 UTF-8 **字节单位**、`apply_patch` 兼容 Windows `\` 与 POSIX `/` 路径规范化及仪器域 Diff 渲染、`bash` 区分非零退出码与工具故障、超长输出展示完整转存路径并支持本地定位，以及将 `origin === "directive"` 与 `wait_subagent` 回执渲染为独立委派/汇报卡片（区分等待超时与已汇合结果，杜绝伪造用户消息）。
  - 实现**仅主代理的冻结参数审批卡片**（`ToolApprovals`）：固定贴附主输入区正上方，一次展示 1 条待决审批及队列计数，完整呈现冻结命令或完整补丁差异、显式标注纯文本 `aiRiskReason`、单条防连点裁决及失效收敛。
  - 实现**纯监控、按需懒加载的可收起子代理面板**（`SubagentDeck`）：集中展示全部活跃与历史子代理的状态与全历史统计、点选历史子代理时按需懒加载正文并支持向上翻页，以及对单个仍在运行的子代理提供独立停止控制（零审批入口、零输入框或追问指令）。
  - 实现主输入区、快捷指令与选择器（`AgentTaskInput`、`useAgentTaskInput`、`useInputPickers`、`ApprovalModeSelect`、`SlashCommandMenu`）：按会话独立选择 Provider / 模型 / 推理档位与审批覆盖模式（`ask` / `auto` / `bypass` / 继承全局），以及全量消耗统计与未知/零值区分格式化（`modelUsage.ts`）。
  - 提供独立无反向依赖的毫秒耗时格式化与展示模块（`features/timing/`：`timing.ts`、`DurationLabel.tsx`），由 `MessageTiming.tsx` 组合单次请求耗时与 Token 明细。
- **不负责**：
  - 不拥有会话状态仓库、21 种事件归约、提交 `runId` 采纳或页签保活外壳（分别归属 `design-frontend-session` 与 `design-frontend-workspace`）。
  - `features/timing/` 严禁反向依赖 `features/agent/`；`features/agent/` 严禁直接导入 `features/project/` 或 `features/workspace/`。
  - 不提供子代理审批界面、运行中子代理插话输入、审批规则库（`ruleId`）或界面级模型/工具配置编辑。

## 2. 对外接口

### 构造与装配依赖

- 工作区传入当前会话双坐标、模型目录及操作回调。主面板使用 `useQuery` 订阅主代理输出，子代理面板通过 `useQueries` 读取子代理输出；输入区通过 Mutation 修改审批模式。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `AgentSessionPanel` | `AgentSessionPanel(props: AgentSessionPanelProps): ReactNode` | 主代理面板包装器，通过 输出查询键 局部订阅高频流增量，组合对话流、主审批卡与输入区 |
| `AgentConversation` | `AgentConversation(props: AgentConversationProps): ReactNode` | 单 Agent 唯一滚动容器（L2 Scroll），实现向上翻页锚点保活、贴底跟随策略与持久化历史 + 实时流无缝衔接 |
| `SubagentDeck` | `SubagentDeck(props: SubagentDeckProps): ReactNode` | 可收起右侧纯监控子代理面板：固定“总览”Tab + 子代理标签轨、点选按需懒加载历史、独立停单个运行中子代理、`Esc` 返回总览 |
| `ToolApprovals` | `ToolApprovals(props: ToolApprovalsProps): ReactNode` | 仅主代理的冻结参数审批闸口卡片：完整展示冻结命令/补丁差异与纯文本 `aiRiskReason`，防连点提交 `resolveApproval` |
| `AgentTaskInput` | `AgentTaskInput(props: AgentTaskInputProps): ReactNode` | 主输入区容器，直接消费单一派生后的模型与推理选择器 props，集成多行草稿框、快捷键发送/换行、`ApprovalModeSelect`、斜杠指令菜单及停止主任务按钮 |
| `ApprovalModeSelect` | `ApprovalModeSelect(props: ApprovalModeSelectProps): ReactNode` | 会话级审批策略选择器（`ask` / `auto` / `bypass` / 继承全局），变更立即持久化并作用于本会话后续新操作 |
| `SlashCommandMenu` | `SlashCommandMenu(props: SlashCommandMenuProps): ReactNode` | 输入 `/` 唤起的锚定快捷指令菜单（`/new` 新建会话、`/compact [focus]` 主动压缩上下文），支持上下方向键、`Tab` 补全、回车执行与 `Escape` 关闭 |
| `useAgentData` | `useAgentData(addr: SessionAddress)` | 订阅名册和快照；按 Agent 独立使用 `useInfiniteQuery` 向上翻页、懒加载历史和局部重试 |
| `useAgentTaskInput` | `useAgentTaskInput(catalog, draft, modelSelection, onDraftChange, onModelSelectionChange)` | 模型目录选择的唯一派生入口：按“显式会话选择 -> 全局默认模型 -> 目录首个可用模型 -> null”一次性派生 `providers`、`providerModels`、`selectedProvider`、`selectedModel`、`modelChoice` 与 `reasoning`，并暴露草稿与选择变更回调 |
| `useInputPickers` | `useInputPickers({ busy, hasModels, reasoningAvailable })` | 管理输入区四个选择器（`provider` / `model` / `reasoning` / `approval`）的互斥开关、Region 边界内定位、键盘导航与外部交互关闭 |
| `history/entries` | `buildConversationBlocks(entries: readonly HistoryEntry[]): ConversationBlock[]` | 纯变换函数：按记录顺序配对 `tool_call` 与 `tool_result`、将相邻未被隔断的 `assistant` 消息合并为连续回复组 |
| `modelUsage` | `combineAgentTotals(base: AgentTotals, progress: RunStats): AgentTotals` | 将持久化累计前缀和与运行中实时增量无失真叠加，产出单 Agent 完整统计 |
| `modelUsage` | `aggregateSessionTotals(agents: readonly AgentTotals[]): AgentTotals` | 汇总主代理与全部子代理的完整累计统计，不重复计算缓存，不受分页或未点开子代理影响 |
| `modelUsage` | `formatUsageSummary(totals: UsageTotals, expectedRequests: number): FormattedUsage` | 严格依据 `*Reports` 区分“未知/未上报”与“已知零值”，部分未上报标下限 `+`，生成展示标签与悬停精确明细 |
| `output/EntryHistory` | `EntryHistory(props: EntryHistoryProps): ReactNode` | `memo` 隔离的历史列表容器：仅接收稳定的 `liveToolsByCallId` 与翻页/重试/跳转回调，渲染顶部翻页控制、局部失败重试并仅向含未配对工具的助手条目下发实时工具态 |
| `output/EntryView` | `EntryView(props: EntryViewProps): ReactNode` | 分派 `message` / `summary` / `error` / `interrupted` / `run_summary` 五类业务历史记录与委派/汇报专用视图 |
| `output/toolPresentation` | `presentToolCall(call: ToolCallView, result?: ToolResultView): ToolPresentation` | 依据组 D 稳定错误码映射工具状态、将 `read_file` 准确格式化为行号区间或 UTF-8 字节范围、规范化跨平台路径并识别超长输出转存路径 |
| `output/PatchViews` | `PatchViews(props: PatchViewsProps): ReactNode` | 解析并渲染 `apply_patch` 完整补丁差异（兼容 `/` 与 `\` 路径，使用仪器域 `--inst-add-*` / `--inst-del-*` 样式） |
| `output/TerminalOutput` | `TerminalOutput(props: TerminalOutputProps): ReactNode` | 渲染 `bash` 命令、工作目录、终端输出与非零退出码（不把非零 `exitCode` 误标为工具系统错误） |
| `output/HandoffViews` | `HandoffViews(props: HandoffViewsProps): ReactNode` | 渲染子代理初始 `origin === "directive"` 委派任务卡片及 `wait_subagent` 结构化汇报卡片（明确区分 `timed_out` 与 `completed`） |
| `output/MessageTiming` | `MessageTiming(props: MessageTimingProps): ReactNode` | 组合单次请求 `DurationLabel` 耗时与分项 Token 展示，将精确计数与首响应耗时写入 `title` |
| `output/messageLinks` | `handleMessageLink(href: string, kind: 'external' \| 'path'): Promise<void>` | 安全分派正文链接：仅 `http:`/`https:` 经 `openExternalURL` 打开，项目内路径经 `revealPath` 定位，拦截危险协议 |
| `timing` | `formatDuration(durationMs: number): string` | 独立纯函数，将毫秒时长格式化为紧凑可读文本（`ms` / `s` / `m s`），零 `agent/` 依赖 |
| `timing` | `DurationLabel(props: DurationLabelProps): ReactNode` | 等宽数字（`tabular-nums`）耗时展示组件，供消息脚注、活动账本行与执行汇总复用 |

## 3. 依赖契约

- 消费的下层端口：`design-frontend-foundation`（`api/agents`、`api/commands`、`api/errors`、`shared/errors`、`components/ui/AsyncStateView`）、`design-frontend-session`（`SessionAddress`、`SessionData`、`sessionKeys`、`SessionAgent`、`AgentHistory`、`PendingApproval`）。
- 遵守的共享契约：
  - `contract-history-jsonl`：物理 `offset` 稳定列表 `key`、工具分页边界对齐保证、5 类历史条目结构、`Usage` 指针语义与 `UsageTotals.*Reports` 计数口径；
  - `contract-error-protocol`：组 C 与组 D 编译期穷尽错误码映射，以及非错误状态边界（`wait_subagent` `timed_out`、`bash` 非零 `exitCode`、`aiRiskReason` 纯文本提示）；
  - `contract-events`：实时流式视图与 `history_appended` 定稿记录无缝衔接、主代理审批单实时增删与 `run_exited_uncommitted` 终态警示。

## 4. 核心数据结构与状态不变量

- **锚点保活向上翻页不变量（`AgentConversation`）**：
  - 每条历史 DOM 节点绑定稳定属性 `data-entry-offset={entry.offset}`；
  - 向上翻页触发前记录当前滚动容器内首条可见条目的 `offset` 与其相对容器顶部的偏移 `topDelta`（以及兜底 `scrollHeight`）；
  - 新页合并后在 `useLayoutEffect`（浏览器绘制前）重新定位该 `offset` 节点并按 `scrollTop += newTopDelta - oldTopDelta` 补偿，保证阅读位置零跳动；
  - 仅在 `submissionRevision` 递增（本次用户消息收到已保存确认）或用户原本处于底部贴底阈值内时自动滚动到底部，用户向上翻阅历史期间绝不强制拉回底部。
- **流式增量与历史列表渲染隔离不变量（`AgentConversation` & `output/EntryHistory` & `output/EntryView`）**：
  - `AgentConversation` 仅向 `memo(EntryHistory)` 传入引用仅随活跃历史工具状态变化的 `liveToolsByCallId`（无活跃历史工具时恒为 `null`）与 `useCallback` 稳定的翻页、重试、子代理跳转回调，绝不透传随 `text_delta`/`thinking_delta` 逐字重建的整包 `streamingOutput`；
  - `EntryHistory` 仅对仍含未配对 `tool_call` 的助手条目透传 `activeRunId` 及命中的 `liveToolsByCallId`，已完成或无未配对工具的历史 `memo(EntryView)` 一律接收 `undefined`，确保高频流式输出与后续轮次工具运行均不击穿已完成历史卡片的 `memo` 边界。
- **模型选择器单一派生不变量（`useAgentTaskInput` & `AgentTaskInput`）**：
  - `useAgentTaskInput` 作为只读模型目录的唯一派生边界，按“显式会话选择 -> 全局默认模型 -> 目录首个可用模型 -> null”一次性产出 `providers`、`providerModels`、`selectedProvider`、`selectedModel`、`modelChoice` 与 `reasoning`；目录为空时不虚构预选，切换 Provider 直接选定其首个可用模型，不存在仅有 Provider 无模型的半选态；
  - `AgentTaskInput` 直接消费上述派生 props 渲染选择器，不对模型目录做二次过滤或查找。
- **工具配对与准确呈现不变量（`history/entries.ts` & `output/tools/`）**：
  - 后端 `ReadBackward` 已保证不拆散工具调用与回执；前端按 `offset` 升序扫描，将 `role === "tool"` 中的 `tool_result` 精确配对至前方最近未闭合 `assistant` 的同 `callId` `tool_call`；
  - 同轮连续工具调用收拢入单张活动账本 `.acts`（展开体 `.act-body` 为扁平仪器域，禁止嵌套圆角卡片）；
  - `read_file` 按行模式明确展示 `startLine`/`endLine`/`nextLine` 行号范围并从精确 `startLine` 起算代码行号，字节模式明确使用 `字节` 单位（`offset`/`limit`/`size`/`nextOffset`），两者绝不混淆或伪造行号；
  - `apply_patch` 统一将路径中的 `\` 归一化展示并与项目相对路径对齐；
  - 工具成功/失败/超时/拒绝/中断徽章 **100% 依据 `tool_result.error?.code` 判定**（组 D 8 个稳定码），绝不对工具输出正文做字符串或正则匹配；超长输出被截断时解析并完整展示转存路径，附带一键 `revealPath` 定位按钮。
- **主代理冻结审批安全不变量（`ToolApprovals`）**：
  - 仅消费主代理 `pendingApprovals`（子代理详情与总览面板严禁渲染审批组件）；
  - 完整呈现冻结原文 `input`：`bash` 展示完整命令、起始工作目录与“不限制路径且不提供 OS 级进程沙箱”安全提示；`apply_patch` 完整展示目标目录（当非项目默认根时）与全部补丁差异；绝不省略或截断待审批内容；
  - 存在 `aiRiskReason` 时以独立辅助说明区明确标注“AI 风险提示（仅供参考）”，绝不作为批准/拒绝逻辑分支；
  - 单条审批点击“批准”或“拒绝”后立即置 `resolving = true` 禁用双按钮，防误连点；后端返回 `generic.not_found` 或 `request.conflict` 时说明审批已失效/已裁决并等待或配合 `tool_approval_resolved` 移除。
- **纯监控懒加载子代理面板不变量（`SubagentDeck`）**：
  - 面板只包含“总览”与“单子代理详情”两类只读监控视图 + 对运行中单个子代理的“停止”按钮；
  - 总览直接消费冷加载探针返回的 `agent.stats.baseTotal`、`agent.run.lastOutcome` 与运行态，打开包含大量历史子代理的会话时零额外历史正文 RPC；
  - 点选某未加载正文（`loaded === false`）的历史子代理时，由 `useAgentData` 触发单次 `readHistoryPage(projectId, sessionId, subagentId, undefined, pageSize)` 懒加载首屏，经 `AsyncStateView` 区分加载中/空/失败重试。
- **全量统计与未知/零值区分不变量（`modelUsage.ts`）**：
  - 单次请求 `Usage` 4 个分项中，`undefined` 代表上游未上报、`0` 代表明确零值；
  - 累计 `UsageTotals` 中，`*Reports === 0` 代表该分项全历史从未上报（渲染为“未上报”或 `--`，绝不伪装为 `0`）；`*Reports > 0` 且分项值为 `0` 时如实展示 `0`；当 `0 < *Reports < expectedRequests` 时在紧凑数字后附 `+` 并在悬停详情中写明“部分请求未上报”；
  - 会话总计 `totalTokens = inputTokens + outputTokens`（缓存读写分项独立展示，不重复计入总计），缓存命中率仅在 `inputReports > 0 && cacheReadReports > 0 && inputTokens > 0` 时计算展示。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 向上翻页：记录首条可见偏移锚点 → `fetchNextPage` 按 `nextCursor` 读更早记录 → 与实时增量按物理偏移去重 → `useLayoutEffect` 恢复视口位置。
  - 主代理审批：`收到 tool_approval_required -> 主输入区上方亮出 ToolApprovals 冻结全文卡片 -> 用户点击批准/拒绝 -> 置 resolving 防连点调 resolveApproval -> 收到 tool_approval_resolved 移除卡片露出下一条`。
  - 历史子代理回看：`在 SubagentDeck 点选历史子代理 -> selectAgent(id) -> 检测 !loaded 触发懒加载首屏 -> AsyncStateView 渲染历史正文 -> 按 Esc 返回总览`。
- **并发与异步边界**：
  - `useAgentData` 以双坐标和代理 ID 隔离分页查询。连续触顶使用 `cancelRefetch: false` 复用在途读取；切离已结束代理时取消查询并清理正文。
  - 归档页签保留浏览，禁用发送和审批模式修改；项目启用后直接恢复。快捷命令（如 `/compact [focus]`）执行期间经 `busy` 锁定输入与发送防并发重复触发。提交与运行中共用停止入口，回执到达前可登记停止意图，等待停止时禁用重复点击。
  - `useAgentTaskInput` 允许在主 Run 执行期间自由切换模型与推理档位，变更只更新当前页签的 React 模型选择状态供下次提交使用，绝不干扰后端已冻结快照的运行中 Run；
  - 主代理与子代理输出按 ID 分键；子代理面板按需组合总览与详情，不订阅主代理的高频输出。
- **失败与异常边界**：
  - 模型目录为空（`catalog.providers.length === 0`）时，选择器明确显示“未配置可用模型”（不虚构默认项），点击发送或触发 `/compact` 前均阻断并统一复用 `AppError('model.not_configured')` 给出配置文件修复指引；
  - 历史分页或子代理懒加载失败时，仅在当前对话区顶部/局部 `AsyncStateView` 展示 `AppError` 与就地重试按钮，保留已渲染历史与输入草稿；
  - 主代理收到 `run_exited_uncommitted` 时，在对话流底部呈现醒目的“任务已退出但历史未确认落盘”终态卡片（`OutputStatus`），与正常 `completed` / `failed` / `interrupted` 明确区隔；
  - 审批裁决返回 `request.conflict` / `generic.not_found` 时在审批卡片内提示原因（如任务已中止或已被裁决），防止静默无反应。

## 6. 代码落点

- 根路径：`frontend/src/features/agent/`（含子目录 `history/`、`output/`）、`frontend/src/features/timing/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（用基于稳定 `offset` 节点的 `useLayoutEffect` 锚点补偿替代虚拟列表复杂估计）**：前提是单页历史条目受分页大小约束且工具卡片高度动态可折叠展开；收益是实现确定无抖动、天然兼容异步展开 Diff/代码块与浏览器原生文本查找（`Ctrl+F`），代价是极端超长手工翻阅数十页后 DOM 节点线性增长。
- **取舍 2（将主代理审批单固定在输入区正上方单条轮转，活动账本内不重复放置审批按钮）**：确保全屏仅存在唯一决策入口，强制用户完整审阅冻结命令/补丁再决策，彻底杜绝多入口并发连点误批。
- **取舍 3（将 `features/timing/` 保持为零 `agent/` 依赖的独立轻量模块）**：耗时格式化与 `DurationLabel` 同时被消息脚注、活动账本与执行汇总多处复用，保持单向零环依赖让计时原语可独立演进。
