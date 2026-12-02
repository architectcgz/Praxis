## 模块 9 / 12：前端会话、运行控制与计时

已通读指定 14 个文件，核对全仓 `frontend/src/` 调用方、API 与 Wails 契约。本档只记录审查结论，未修改仓库、未运行测试、未启动服务。

### `frontend/src/features/session/`

**`applySessionEvent.ts`**

- `frontend/src/features/session/applySessionEvent.ts:11–14,78–81,99–109,132–145` — **没有新数据也会发布新快照。** `update` 的所有调用都已通过 `if (!current)`，无需重新查同一个 Agent；请求合并即使拒绝了旧 `historyEnd`，`agent/history/entries.ts:11–18` 仍先复制 Map；Turn 结束即使找不到对应流式回合也复制输出；Run 结束还先展开 `endedRuns` 再构造 Set。只在数据实际变化时复制并通知，已接纳的终态不重复登记。保留 `requestId/historyEnd` 去重、旧 Run 隔离及三种独立 Turn 结束事件。
- `frontend/src/features/session/applySessionEvent.ts:83–104` — **时间字符串字典序不是 Go 时间序。** Wails `backend/wails/bindings/agent_events.go:62–73` 直接投影 `time.Time`，小数秒长度可变；同一秒的 `.123Z` 与 `.1234Z` 按字符串比较会反序。优先按 Run 身份判定；确需比较时间时改用能处理该格式的时间比较，不删迟到事件保护。
- `frontend/src/features/session/applySessionEvent.ts:27–34`、`frontend/src/features/session/sessionStore.ts:138–143` — **目录标题反写会话快照。** 标题事件已经更新页面，`workspace/useSessionPage.ts:50` 又把目录标题经 Effect 写回，且不判等。目录较旧时还会把页面标题改回去。将目录标题用于对应会话的展示派生或在同一事件入口分发，不再由 Effect 把目录值覆盖详情；详情 `updatedAt` 无读者，可停止在 store 写入该副本，保留目录排序使用的时间。Wire 字段是否删除沿用模块 8 决议。

**`sessionStore.ts`**

- `frontend/src/features/session/sessionStore.ts:113–120,153–161`、`frontend/src/features/session/applySessionEvent.ts:56–75` — **未知 Agent 占位没有实际入口。** `workspace/SessionWorkspace.tsx:71–88` 选择主代理或现有子代理；`SubagentDeck.tsx:237–240,265,323–333` 从已有列表选择；交接卡片也要求目标已在活动目录（`HandoffViews.tsx:72–74,112,263–286`）。去掉 `select` 中补造未知子代理的分支及 `subagent_started` 为该占位保留的字段合并，主代理初始化保留。后端 `coordinator/subagent.go:98–145` 的启动事件已携带准备阶段条目，不删这批历史。
- `frontend/src/features/session/sessionStore.ts:25–29,128–136`、`frontend/src/features/session/applySessionEvent.ts:128–130,152–155` — **重看已归档子代理会让总用量倒退。** 释放时已保留汇总；重新点开只加载最新页，`entryUsage` 立即用部分请求替代归档汇总；再切走还会把部分页汇总写回归档。`agent/useAgentData.ts:74–82` 随后把它算入会话总计。区分完整归档和当前分页覆盖范围，不用部分页覆盖完整汇总，也不把两份重叠用量相加。保留释放正文、按需回读和过期分页响应检查。

**`useSessionData.ts`**

- `frontend/src/features/session/useSessionData.ts:7–29,31–40` — **首屏失败没有重试入口，加载与关闭错误也无法通过横幅关闭。** 唯一加载入口是 Effect；`workspace/useSessionPage.ts:57–68` 展示 `sessionError`，但其 `clearError` 不清这一来源，而 `SessionWorkspace.tsx:119` 仍有关闭提示按钮。区分加载结果和关闭反馈，为失败快照提供重试，让关闭提示只清反馈、不伪装加载成功；在错误入站时解包一次，不随页面重渲染反复解包。重试保留先订阅、再查询及代次保护。
- `frontend/src/features/session/useSessionData.ts:31–38` — **关闭只有展示态，没有同步门闩。** 外层禁用依赖 `SessionWorkspace.tsx:90–100` 用 Effect 上报 `busy`；而删除确认会先消失再等待删除（`project/SessionActions.tsx:138–144`），标签关闭只看页面自己的 `busy`（`WorkspaceHeader.tsx:83–88`）。同一会话的删除和关页因此可以分别发起后端关闭。关页入口应合并同一笔在途关闭，工作区按会话协调关闭与删除。保留先等在途 `SelectSession` 落定再关闭的顺序；这里的 `.catch(() => undefined)` 仅用于等待其结束，不是吞掉加载错误。

**`useSessionCatalog.ts`**

- `frontend/src/features/session/useSessionCatalog.ts:6–10,12–38` — **同一轮目录查询仍能覆盖更新的标题通知。** 某项目列表先返回旧标题，其他项目尚未返回时，实时标题已写入目录；`Promise.all` 完成后却整批覆盖。查询代次只能挡旧查询，挡不住这一轮查询与事件交错。发布时按会话保留查询期间收到的较新标题，不把已删除或不在结果集的会话补回来。`catalog.current` 只给标题更新读，可改用纯函数式更新，按一次查找替换，去掉整份 state/ref 镜像和 `some → map` 双遍历。保留更新时间排序和过期查询丢弃。

**`useSessionCommands.ts`**

- `frontend/src/features/session/useSessionCommands.ts:31–57,67–81,91–105,113–126` — **防串台代次晚于实际选择更新。** `workspace/useWorkspaceData.ts:33–38` 已在选择入口同步更新当前会话，但这里等被动 Effect 才换代；创建完成后可能用旧代次拉回选中项。由选择入口同步提供视图代次，仅用它保护自动选中和视图相关反馈；已经成功的重命名、删除仍按目标 ID 更新目录。保留全局操作门闩，不因切页而提前放开仍在途的操作。
- `frontend/src/features/session/useSessionCommands.ts:34–128` — 四项操作重复管理同一个忙碌门闩、错误清理和结果收尾，可在本 Hook 内共用这一段，不抽成通用请求框架。`revealSessionFile` 的布尔值最终被 `project/SessionActions.tsx:130` 丢弃；创建结果从 `ProjectWorkspace.tsx:91–96` 或 `/new` 进入，最终也无布尔读者（`useSessionPage.ts:52–55`、`SlashCommandMenu.tsx:63–66`）。删这两条结果的空转，不删删除和重命名的成功判定。目录刷新失败由目录层报告，不把已成功写入的操作误报为可重试的写入失败。

**`SessionPanel.tsx`、`SessionEmptyState.tsx`、`styles.css`**

- `frontend/src/features/session/SessionPanel.tsx:5–15,23`、`frontend/src/features/session/SessionEmptyState.tsx:3–9,66–72` — 两个 `SessionPanel` 调用都传 `projectsCount` 和 `onOpenProject`（`ProjectWorkspace.tsx:304–310`、`SessionWorkspace.tsx:148–154`）；`SessionEmptyState` 唯一入口亦完整转发。收为必传，去掉双重默认值和“无项目却没有新建入口”的未使用分支。`children` 可选则有实际调用；保留加载状态与滚动容器。
- `frontend/src/features/session/styles.css:15–16,29–39,54–60,140–145` — 类名均有引用，但部分声明没有效果：`--session-content-padding` 唯一读取在 `agent/output/conversation.css:1024`，回退值同为 `24px`；`.session-empty-state` 的 `flex` 不作用于非 Flex 父级 `.scroll-region`；Hero 的居中文本可继承；操作区两分支只渲染一个子项，`gap` 不起作用。只清这些声明，保留宽度、断点、唯一滚动层及减少动效规则。

### `frontend/src/features/run/`

**`streaming.ts`**

- `frontend/src/features/run/streaming.ts:24–41,58–64` — **重试成功后仍沿用旧错误状态。** `backend/internal/engine/modelcall/caller.go:131–166` 在两次尝试之间就能发 `error`；新的迭代 `model_request_started` 会清事件列表，却继续保留 `output.error`。`AgentConversation.tsx:175–183` 因此仍将新尝试视为非活动，并可能继续展示旧提示。让后续结构化请求事件接替该次尝试的实时错误，已落盘的失败记录继续显示；不要把所有 `error` 当成 Run 终态，也不要靠错误文案区分。
- `frontend/src/features/run/streaming.ts:8–12,24–41,44–53` — 唯一调用 `session/applySessionEvent.ts:147` 的 `agentId` 已在 `event.agentId` 中；没有旧回合时还先建占位对象再拷贝。直接用事件身份、按存在与否构造新回合；完成入站验证后，必有 Turn 的分支不必各自重判，仍保留请求事件可不带 Turn 的契约。不要移除实际变更所需的不可变复制，也不混合文本与思考增量。

**`useRunControl.ts`、`useRunSubmission.ts`**

- `frontend/src/features/run/useRunControl.ts:9–30` — **停止失败的归属靠 Effect 清空，而不是跟着目标 Run。** `workspace/useSessionPage.ts:32–35` 在切换被检视子代理时复用 Hook；旧错误在目标变化后仍可能先被渲染，Effect 又为一次身份变化在 cleanup/setup 各推进一次代次。让反馈记录请求目标与选择代次，只展示仍归属当前目标的反馈；保留同步 `pending`，且停止成功仍等后端终态，不本地假造结束。
- `frontend/src/features/run/useRunSubmission.ts:23–50` — 非空输入与模型选择检查有即时交互用途，不能因后端也校验而删除。绑定失败只调用一次 `describeError`，携带稳定码；“打开设置”由 `SessionWorkspace.tsx:116–118` 按码判断。真正需调整的是下列启动回执与提交身份契约，不是移除同步门闩或把失败反馈改成文案匹配。

### `frontend/src/features/timing/`

- `frontend/src/features/timing/DurationLabel.tsx:7–20` — `DurationLabel` 的三处调用（`EntryView.tsx:71`、`MessageTiming.tsx:16`、`ToolCallViews.tsx:168`）都传 `label=""`，默认“耗时”分支没有读者。删此组件的 `label` 参数；`RunDuration.label` 同时有默认和“运行中”调用，保留。`compact` 也有真实用途，仍保留悬浮提示中的首响应。
- `frontend/src/features/timing/DurationLabel.tsx:24–42` — 静态耗时也创建时钟 state，运行中的 `startedAt` 又在每次 100 ms 刷新时重解析。仅为有有效开始时间的实时估算启用时钟，复用解析结果。`backend/internal/timing/timing.go:5–10` 只把缺失耗时定义为“未结束或无法确定”，这里不应从缺值推断“中断”。保留 100 ms 展示精度、卸载及换目标的清理、结束后优先实测和真实 `0 ms`。
- `frontend/src/features/timing/styles.css:4–13` — 两个选择器都在用，但 `display`、`flex-wrap`、`gap`、`font-variant-numeric` 又在 `agent/output/conversation.css:918–927` 原样声明。计时样式只拥有排列与数字对齐；对话侧只留颜色、字号、行高等上下文规则。

### 跨前后端契约：待用户拍板

- **启动成功到状态接纳之间有空窗。** `frontend/src/features/run/useRunSubmission.ts:38–50` 在 RPC 成功后解锁，却忽略 `runId`；`backend/internal/engine/coordinator/coordinator.go:268–272` 启动 goroutine，`run/execute.go:101–115` 另行写入并发布 `run_started`，回执可以先到。此时前端仍允许发送，后端再以 `agent.executing` 拒绝。若要填上空窗，保留模块 8 原待删的 `StartRunResponse.runId`，用它关联“已受理、待接纳”的提交；也要处理事件先于回执、甚至已经终结的顺序。不用回执代替运行事件。
- **复用 `submissionId` 不等于幂等启动。** `frontend/src/features/run/useRunSubmission.ts:35–38` 失败后复用同一输入身份；后端用它生成输入条目 ID（`backend/internal/engine/run/execute.go:28–45`），但每次准入仍新建 Run ID（`run/run.go:77–84`），未按提交身份查回已受理结果。回执丢失、原 Run 已结束后重试，可能再次执行。拍板要的是稳定输入身份还是可安全重试的启动契约；后者必须在后端确认已受理结果，不能只靠前端 UUID。
- **终态落盘失败后，前端缺少“已退出但未提交终态”的事实。** `backend/internal/engine/run/settle.go:79–110` 提交成功才发 `run_ended`；失败后协调器释放执行槽、另发普通 `error`（`coordinator/run.go:256–291`）。前端只有 `applySessionEvent.ts:99–126` 会解除 Run 活跃状态，主输入因此可能一直被禁发。确认是补结构化的运行期失败通知，还是提供明确的状态重新查询入口。不要伪造已落盘终态，也不要把普通重试错误视为结束。

**错误处理复核：** 模块 8 已记录的审批解包位置和 Run 终态裸码兜底仍适用，本次不重复立项。模块内没有按 RPC 错误文案分支。已拍板的 `turn_started`、`run_ending` 和三种 Turn 结束事件全部保留。

**确认无独立实质清理项：** `frontend/src/features/timing/timing.ts`。`formatDuration` 有计时标签和首响应提示两类调用，非法数值兜底与各时间档位均有效。
