## 模块 10 / 12：前端 Agent 面板与交互

已通读指定 18 个文件，核对全仓 `frontend/src/` 的调用、动态类名、样式加载顺序及相关后端契约。本档只记录审查结论，问题尚未修复。未修改仓库或生成绑定，未新增或运行测试，未启动服务。

### 对话、历史与数据

**`AgentConversation.tsx`**

- `frontend/src/features/agent/AgentConversation.tsx:11–23,46–78,113` — **视图身份重复维护。** `AgentConversationProps` 无外部类型读者；两个调用点都按 Session + Agent 加 `key`（`AgentSessionPanel.tsx:52–54`、`SubagentDeck.tsx:472–474`），也都传 `agentDirectory`。类型可私有化、目录改必传；移除只在首次挂载成立的 `switchingView`、`previousViewRef` 及内层 Provider 的同粒度 `key`。保留新视图初次贴底、主代理发送成功后恢复跟随；审批提交的生命周期另见下文。
- `frontend/src/features/agent/AgentConversation.tsx:55–63,151–183` — 每次输出更新先 `some`、再 `filter`，两次构造回合键；`output/EntryHistory.tsx:90–100` 又为每条匹配消息线性查找流式回合。按回合身份一次拆出未落盘回合和待补历史事件，用索引供历史行读取，不必复制整个 `StreamingOutput`。保留**已落盘正文不重显、迟到工具事件仍能补挂、历史与实时错误去重**。
- `frontend/src/features/agent/AgentConversation.tsx:67–104,121–140`、`frontend/src/features/agent/conversation.css:11–15` — **旧页插入不保留阅读锚点；贴底也没覆盖尺寸变化。** 加载更早历史只关闭跟随，CSS 又关闭浏览器滚动锚定，前插后原消息会移位；审批闸口出现或输入框增高只改变线程可视高度，不触发当前子树观察器。前插后恢复同一消息的视口偏移；将贴底更新收拢到同一路径，覆盖内容与可视区尺寸。平滑回底的中途 `scroll` 不应把程序滚动判成用户离底。保留用户主动离底、回底按钮、新提交贴底及减少动效行为。

**`AgentSessionPanel.tsx`**

- `frontend/src/features/agent/AgentSessionPanel.tsx:9–15,46–57` — 唯一调用在 `SessionWorkspace.tsx:155–194`，已拿到首屏快照并传目录。首屏加载由 `SessionPanel.tsx:16–31` 负责；这里的 `loading` 实际会因旧页加载替换整段对话，见 `useAgentData.ts`。移除该替换分支，保留局部流式订阅。当前订阅整张输出表，任一 Agent 的 delta 都会重跑主面板；用主 Agent 的输出作为快照，右侧详情同样只看被检视 Agent，总览仍可读取多 Agent 输出。不把高频订阅提到工作区。

**`useAgentData.ts`**

- `frontend/src/features/agent/useAgentData.ts:25–68` — **请求身份比历史缓存生命周期长。** `sessionStore.ts:113–136` 切离非活跃子代理时可清历史并重置 `loading`，但请求号只在发起新请求时更新或卸载时清空。切走后再切回、补读尚未启动时，旧请求仍能通过 Hook 的 `belongs()`，目前靠 store 再查 `loading` 丢弃。把请求身份与当前历史加载关联，释放历史或销毁会话时明确失效；失败和成功走同一验收条件。保留每 Agent 分页互斥、游标、旧响应隔离，以及仍有效的后台缓存。四个分页／重试入口可共用目标与游标决策；子代理操作绑定渲染该按钮的 Agent，不在点击时改取另一份当前选择。
- `frontend/src/features/agent/useAgentData.ts:58–63,95–112` — **用“没有消息”代替“还没有首屏”。** `backend/wails/bindings/history.go:150–192` 分开投影消息与模型请求，有页、有游标不代表有 `entries`。这种情况下加载旧页会卸载主对话和输入控件；反过来，首次检视未读子代理会在 Effect 发请求前先显示空态。按有无首屏页及加载结果派生状态，旧页加载或重试留在原对话内，保留“加载中 / 失败 / 已加载但为空”的区别。
- `frontend/src/features/agent/useAgentData.ts:70–83,113` — `byId` 任一条目的加载、错误或状态变化都会重做全部历史索引、重扫所有请求用量，再遍历一次合计；调用方仅为 `SessionWorkspace.tsx:56–64,203–234` 和 `useSessionPage.ts:31–43,70–90`。按实际变更的请求集合复用单 Agent 用量，不在仅有加载态变更时重算；归档与部分页覆盖沿用模块 9。`outputStore` 只是挑出原 store 两个方法，已有 `AgentOutputSource` 类型约束，可直接传 `store`。`selectedAgentID` 不是无人消费，但其唯一读者只为派生右侧视图，可与 `SubagentDeck` 的重复身份一并收掉。

**`history/entries.ts`**

- `frontend/src/features/agent/history/entries.ts:3–5,11–18` — `mergeMessages` 先拼数组，再为每条造键值对；`mergeRequests` 即使拒绝整批旧事实也复制 Map。调用集中在 `sessionStore.ts:90–105,128–136` 与 `applySessionEvent.ts:56–81,132–135`。消息直接按 ID 合并，保留原有顺序和重复 ID 的覆盖优先级；请求首次接纳变化时才复制，未变化返回原引用。与模块 9 的 store 判等联动，保留 `requestId/historyEnd` 以及“先读结果、后读开始”的保护。

### 输入、选择器与审批

**`AgentTaskInput.tsx`、`useAgentTaskInput.ts`**

- `frontend/src/features/agent/AgentTaskInput.tsx:49–66,78–97,164,205` — `inputID` 只写到 textarea 的 `id`，无 `label`、DOM 查询或其他引用；`composer-model-picker`、`composer-reasoning-picker` 也无选择器或查询消费者，可删，保留实际支持窄屏和定位的 trigger／popup 类。模型列表每次敲字都重建 Provider Map、过滤并查找；`useAgentTaskInput.ts:10–33` 又重查同一模型并将 `modelSelection` 拆成三个重复返回值。按目录变化派生选项和选中模型，显示与提交共用一个选择对象。发送判断只取一次裁剪后的文本，不改写草稿或请求正文。
- `frontend/src/features/agent/AgentTaskInput.tsx:72–91` — 对同一草稿，双栏展开、窗口缩放或隐藏会话重新显示都会改变实际换行，但高度只随 `input` 重算。`ProjectWorkspace.tsx:210–225` 保留非活动会话，`SessionWorkspace.tsx:108` 只隐藏。按可见宽度变化重新量高，保留高度上限和内部滚动；不要把量高和自动聚焦绑在一起，避免切页抢焦点。
- `frontend/src/features/agent/useAgentTaskInput.ts:5–26`、`frontend/src/features/agent/AgentTaskInput.tsx:58–65` — **重载目录后显示与提交可能不一致。** 手选覆盖永久压过新目录；旧等级被删时滑块显示第一档，`useRunSubmission.ts:35–38` 却仍提交旧等级，后端按完整选择查目录并拒绝（`backend/internal/model/model.go:158–176,192–201`）。用当前目录派生唯一有效选择：保留仅选 Provider、尚未选模型的中间态；同模型等级失效时用该模型默认值，模型失效时明确回退或提示重选，不静默发送另一模型。只影响下一次提交。

**`SlashCommandMenu.tsx`**

- `frontend/src/features/agent/SlashCommandMenu.tsx:16–20,42–60,68–126` — 外点与焦点离开做同一判断，监听却随每次输入重挂；可共用 Effect Event，外部监听随菜单可见性建立和释放。**前向 Tab 补全为完整命令后，菜单仍开，再按 Tab 仍被吞**；保留首次补全，已无可补全内容时允许正常离开。方向键更新 `aria-activedescendant` 时还需保持候选在限高列表内可见。保留 IME 检查、Enter 执行、Shift+Enter 换行、Escape 关闭及鼠标选择。
- `frontend/src/features/agent/SlashCommandMenu.tsx:6–13,62–66,100–128` — `onCommand` 的布尔结果被 `void` 丢弃；另一路 `useSessionPage.ts:52–55` 也只等待、不读结果。与模块 9 的 `/new` 返回值联动，移除这条无人消费的布尔契约。菜单关闭可直接返回 `null`，不造空 Fragment；保留工作区负责执行、报错和清草稿的职责。

**`useInputPickers.ts`、`ApprovalModeSelect.tsx`**

- `frontend/src/features/agent/useInputPickers.ts:19–58,60–121` — **弹层可用性与监听生命周期不一致。** `busy`、模型或推理等级失效在被动 Effect 才关闭；审批设置是否可用未纳入，`ApprovalModeSelect.tsx:55–67` 可以先卸载菜单，监听却仍捕获旧节点。由同一可用条件决定渲染、`aria-expanded` 与监听；失效时只在焦点仍属该菜单时恢复到可用控件。定位判定空间不足后应停止后续聚焦和注册。保留 Region 限位、外点、Escape、Tab、方向键及完整 cleanup；不要将真实 DOM 同步改为纯计算。
- `frontend/src/features/agent/ApprovalModeSelect.tsx:23–36,44–49,67–83` — 点击当前 `sessionMode` 仍写库；`backend/internal/storage/session.go:111–118` 会改 `updated_at`。相同选择只关闭菜单，实际保存时先锁定入口，拒绝已禁用操作。`savingRef` 是同步门闩，`saving` 是展示态，均有用途；保留 `null` 继承、失败时的公开说明与“已发起审批不受新模式影响”。

**`ToolApprovals.tsx`**

- `frontend/src/features/agent/ToolApprovals.tsx:16–29,45–50,83–96` — **按钮禁用不等于审批互斥。** `decide` 没有同步门闩；右侧总览（`SubagentDeck.tsx:552–561`）与详情（`:466–489`）各自挂 Provider，提交中切视图即可得到未禁用的另一组按钮。成功回执若先于 `tool_approval_resolved`，`finally` 也会先解锁旧条目。将提交状态放到两种视图共用、切换时不销毁的会话所有者，按 Session／Agent／Run／Call 校验当前待审批项并加同步门闩；失败允许重试，已接纳的旧项不再提交。保留后端 `backend/internal/engine/approval/gate.go:134–152` 的原子归属校验，不用前端状态代替后端裁决。
- `frontend/src/features/agent/ToolApprovals.tsx:17–39,83–85`、`frontend/src/features/agent/SubagentDeck.tsx:625–661` — **总览吞掉审批失败，详情错误又可能挂到下一条。** 总览只读队列、忙碌和提交方法，不渲染 `decisionError`；详情保存的是无身份字符串。让两处消费同一笔有身份的反馈。`useToolApproval` 的唯一读者 `output/ToolCallViews.tsx:165–173` 只需冻结的待审批项，不必展开整个 context；按 Run／Call 直接读取，不让纯输出依赖提交状态。`read_file` 的范围文案按模块 8 改为字节偏移／上限，保留显式 `0`，不改冻结参数。

### 子代理面板与用量

**`SubagentDeck.tsx`**

- `frontend/src/features/agent/SubagentDeck.tsx:17–22,170–184,232–235,324–325,414` — Props 类型无外部引用。`'overview' | string` 等同 `string`，且唯一调用 `SessionWorkspace.tsx:67–69,218–223` 的 `activeView` 和 `inspectedSubagent` 均源自同一选择。只用被检视 Agent 派生总览／详情，删除重复判断，不改变返回总览时选回主代理的行为。
- `frontend/src/features/agent/SubagentDeck.tsx:157–184,322–376,419` — **隐藏会话也响应 Escape。** `ProjectWorkspace.tsx:210–225` 会保留多个实例；每个 Deck 都监听 `window`，只检查 `modalOpen`，也不理会斜杠菜单已 `preventDefault()` 的 Escape。限定到当前可见面板并尊重已消费事件。名单浮层缺外点关闭及键盘关闭后的焦点归还；标签轨声明 `tablist/tab`，却没有方向键或关联的 `tabpanel`。若不实现完整 Tab 交互，使用普通切换按钮即可。保留现有横滑滚轮及监听释放。
- `frontend/src/features/agent/SubagentDeck.tsx:42–98,138–155,186–230,247–258,380–405` — 状态先用于排序、再用于计数、过滤、分组和逐行渲染；起止时间在边界和每行重复解析，文本摘要命中后又提取一次，名单打开还重算同一摘要。为面板派生一次状态与时间，摘要只随对应历史／输出变化；避免用时间字符串字典序排序可变精度的时间戳。1 秒时钟仅总览的活跃时间线需要，进入总览或重新活跃时用当前时间，不让详情和隐藏会话持续重算。保留优先级、实时进度、时长兜底；“已交付”按执行结果统计，不拿 `done` 配色同时代表空闲、仅历史和已交付。`useSessionPage.ts:76–89` 的顶栏计数一并对齐。
- `frontend/src/features/agent/SubagentDeck.tsx:401–405,448–459` — 名单无条件显示输入／输出数，详情有任一缓存计数就同时显示读、写，都会把未上报显示为 `0`。按 `has*` 分项展示，和同文件 `:280–287` 的时间线一致，保留真实零值。

**`modelUsage.ts`**

- `frontend/src/features/agent/modelUsage.ts:45–131,134–205` — 单请求展示为每个分项构造互为反值的 `hasX/missingX`，随后在 `hasX` 成立的分支再传 `missingX`，这些分项的缺失后缀永远不出现。唯一调用 `output/MessageTiming.tsx:12–22` 同时消费短标签和详情，保留两种输出；直接从可空计数派生存在性，统一两个汇总出口的总量／命中率计算。保留真实 `0`、部分总量的下限标记、缓存不重复计入总量；会话底栏 `SessionWorkspace.tsx:203–211` 也不应把仅上报缓存的用量写成“总计 0”。所有导出均有业务读者。

### 样式

- `frontend/src/features/agent/composer.css:79–106,147–167,213–215,467–491` — 全仓无 `.composer-icon-button` 消费者；`.composer-approval-error button` 不匹配 `ApprovalModeSelect.tsx:81–83` 的两层 `span`，其单子项 `gap` 也无效。清除这两组遗留及重复的 focus 背景／边框重置、桌面审批 trigger 的同值 `max-width`、`720px` 下重复的 `flex-wrap`。保留父壳聚焦描边、禁用状态及 `460px` 的宽度覆盖。
- `frontend/src/features/agent/conversation.css:11–40` — `.thread` 只与 `.message-thread` 同时出现在 `AgentConversation.tsx:117`，无其他选择器或 DOM 查询，可以删除别名并合并同一滚动容器的规则。保留唯一滚动层、滚动槽和实际被 `output/` 使用的三档间距变量。
- `frontend/src/features/agent/styles.css:57–65,84–102` — `.thread-error-box` 的 `align-items`、`margin-top` 被后加载的同 specificity `.message-error-box` 覆盖（`styles/workspace.css:9,16`、`output/conversation.css:64–77`）。若要保留专用布局，显式限定该组合，而不是保留两条无效声明。回底按钮没有须覆盖的 `:active` 变换；`.thinking-details-streaming` **有**动态出处（`output/ThinkingDetails.tsx:11`），但唯一的 `padding-right: 0` 没有非零基线可覆盖。可同步清掉该装饰类，不改思考区展开逻辑。
- `frontend/src/features/agent/subagent-deck.css:2–4,152–177` — `.subagent-deck` 的 `position: relative` 与同节点 `.workbench-sheet` 重复（`SubagentDeck.tsx:306`、`workspace/styles.css:36–38`），后者已为名单浮层提供定位。`.deck-dot.is-done` 与基础色同值，可省该声明，但**不能删基础圆点或完成色变量**：`SessionWorkspace.tsx:132` 和 `output/HandoffViews.tsx:475–490` 都复用圆点，后者还存在依靠基础色的动态类。时间线及状态令牌在 `global.css`、`theme-dark.css` 均有定义和实际读者。

### 跨模块联动／待拍板

- **`ruleId` 是否退出公开协议。** `ToolApprovals.tsx:68` 是 `frontend/src/` 唯一业务读者；模块 5 已确认当前待审批路径恒为 `default`，模块 7 已记两处 Wails 投影。若退协议，连同“命中规则”行和两处投影一起清；若维持兼容，在边界给默认值，不保留内部占位。四项审批身份、冻结参数和真实审核结论不动。
- **审批模式回执与配置通知的所有权。** `ApprovalModeSelect.tsx:29–32` 的回执与 `applySessionEvent.ts:15–24` 的通知都整份覆盖设置。配置重载先抓会话覆盖快照再发通知（`backend/internal/engine/coordinator/coordinator.go:247–260`、`backend/internal/service/configuration/service.go:111–127`），与另一个会话发起的模式保存交错时，旧覆盖或旧全局值可能最后到达。优先明确由保存确认会话覆盖、配置通知更新全局值，再派生有效模式；若继续传整份快照，则需定义新旧顺序。保留继承语义和已经冻结的审批。
- **总览是否保留就地审批。** `SubagentDeck.tsx:629–651` 仅给摘要：例如补丁只给路径或工具名，却可直接批准；完整冻结预览在 `ToolApprovals.tsx:61–81`。若保留就地决定，应复用同等必要的预览、互斥和反馈；否则总览只负责跳转详情。不能用模型原始工具参数替代冻结内容。
- **默认页长与错误契约。** `useAgentData.ts:33` 只传游标；`limit: 50` 实际在 `frontend/src/api/agents.ts:51–52`，按模块 7／8 交后端默认，保留显式页长校验。RPC 失败目前经 `readableError` 单次处理，公开说明优先、无说明才按码兜底，本模块没有按错误文案分支。Run 终态裸码及审批入站解包沿用模块 8，不重复立项。`turn_started`、`run_ending` 与三种 Turn 结束事件全部保留。

**确认无独立实质清理项：** `frontend/src/features/agent/types.ts`（两种流式类型均有消费者）、`frontend/src/features/agent/theme.css`（回底按钮基础及悬停材质均生效，无重复布局声明）。
