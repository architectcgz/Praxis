## 模块 6 / 12：后端执行引擎核心

已通读 `run/`、`coordinator/` 全部 13 个文件，核对了 `service/`、`bootstrap/`、Wails、前端消费者及模块 1–5 的相关链路。以审查时工作树为准，四处本地修改原样保留。**本档只记录审查结论，问题尚未修复。** 未修改仓库文件、未运行测试、未启动服务。

### `run/compression.go`

- `backend/internal/engine/run/compression.go:60–72,119–146` — **当前版本已消除压缩入口单独计算一次 `EstimateOverhead` 的开销；剩余重复发生在同轮不同阶段。** 压缩、发送前检查、追加提示后再次估算都走 `modelcall/caller.go:380–398`，重复展开工具目录、序列化请求定形字段。压缩未改变上下文时可复用本轮估算；改变上下文或添加提示时，只重估变化部分。保留实际发送前的容量检查，并确保用量锚点对应真实发送的上下文。`context.Compress` 再算一次原始正文已记入模块 1；不能拿校准后的总量替代它。
- `backend/internal/engine/run/compression.go:90–91,152–166`、`backend/internal/engine/run/execute.go:160–162` — **摘要总时限可误报为 Provider 故障。** `summarizeContext` 的独立时限先于整次 Run 到期时，`Caller.Do` 可返回裸 `DeadlineExceeded`；`compress` 把它归为 Provider，外层又走同一个分类函数。已带 Provider 码的错误不会重复套壳，但首次误分类会让 `settle.go:130–132` 跳过超时分类。区分摘要总时限、Provider 请求失败、容量错误和压缩内部错误；已分类结果直接上送，保留 `%w`。不改四级降级、转存失败保留原文、摘要先落盘后使用。

### `run/execute.go`、`run/run.go`

- `backend/internal/engine/run/execute.go:177–183` — **Turn 结束事实保存失败会丢掉原始 Turn 错误。** `finishTurn` 返回保存错误后，`Execute` 结算和 `coordinator/run.go:226–229` 日志都拿不到 `turnErr`。让保存失败成为主错误，原模型或工具错误继续留在错误链中；结束通知仍只在保存成功后发出。
- `backend/internal/engine/run/execute.go:137–143,184–190`、`backend/internal/engine/run/subagent.go:187–231` — 主 Run 每轮都加锁抽取不可能收到的子代理指令，完成时又检查一次。唯一写入入口是 `coordinator/subagent.go:166–171 → Subagents.SendToSubagent → receiveInstruction`，只面向子 Run。按角色处理报告或指令；普通接纳只需返回 `error`，只有结束路径需要知道是否接纳了新指令。保留子 Run 的“队列为空与停止接收”原子切换及锁外落盘。
- `backend/internal/engine/run/run.go:39–43,66,83,121,129,201–203` — `ParentCallID` 在 Run 内只用于判断主子角色，真实父调用关联由 `coordinator/subagent.go:137–146` 的 `SubagentStarted` 发布，可让 Run 直接接收角色。`AppendEntry` 无包外直接调用；`modelcall.Call.AppendEntry` 是本包在 `turn.go:139` 注入的函数值，可私有化。`BindCancellation` / `Cancel` 的唯一业务消费者是 `coordinator/subagent.go:87,108`，调用处已经持有 `parentActive.cancel`；去掉 Run 内第二份取消句柄，不改父 Run 因子代理存储失败而取消的路径。
- `backend/internal/engine/run/run.go:111–118,174–187`、`backend/internal/engine/run/settle.go:56–60` — `FinalStopReason` 和 `FinalAssistant` 总是成对设置、清空；前者唯一读点是终态统计。直接从已选中的最终助手条目取停止原因，保留磁盘上的两个统计字段。

### `run/run_tools.go`

- `backend/internal/engine/run/run_tools.go:19–42,45–83` — 工具目录冻结后，仍在排序比较、加载过滤、解析执行对象和 `list_tools` 中反复调用 `Definition()` 或 `ExposeInitially()`。`newRunTools` 唯一调用点是 `execute.go:135`；`Tool.Definition` 的契约已保证只读。构造时取一次定义和初始暴露属性，用它们生成有序目录和查找索引。模块 2 已记上游目录的多余排序；最终组合目录仍须排序，不能省掉授权过滤。
- `backend/internal/engine/run/run_tools.go:45–54`、`backend/internal/engine/run/execute.go:148–177`、`backend/internal/engine/run/turn.go:16–23,99` — `ModelContext.LoadedTools()` 已返回排序去重集合，轮首做授权交集时又排序去重；同一个结果既在 `request.LoadedTools` 中，又作为独立参数传入 `runTurn`。轮首直接对有序集合求交，执行消费同一请求快照；压缩可复用过滤前的完整加载事实，避免再扫历史。**摘要保存完整集合，请求只使用当前获准的延迟工具；本轮加载下一轮才生效。**

### `run/tools.go`、`run/turn.go`

- `backend/internal/engine/run/tools.go:74–95,143–152` — **执行器返回的编排错误被直接公开。** 唯一执行实现 `toolexecution/executor.go:184–206,235–237` 可返回参数编码、Hook、审核或存储错误；这里的 `failures[index].Error()` 同时流入 `ToolResult` 事件及持久化回执。编排失败用明确可公开的说明或安全兜底，原错误原样交给 Run 结算；已有可靠结果不覆盖、不重跑。同处的“请用 `list_tools` / `load_tools`”只应在本次目录确实暴露这两个工具时给出。
- `backend/internal/engine/run/tools.go:195–249` — 每批都克隆、合并、重排加载列表并重算工具开销，即使没有成功回执新增工具；未超限也构建了排序索引。复用本轮已算出的请求开销，只在下一轮实际展开集合改变时重算；超限后再准备候选排序。当前先写文件再判断引用是否更短，可能留下未采用的文件；统一转存的取舍与清理，只清理确定未被引用的产物。保留下一轮工具预算、已有文件引用跳过、失败时记录诊断并保留原文。转存后反解自己刚生成的路径已记入模块 2。
- `backend/internal/engine/run/turn.go:45–60,143–160` — `Caller.Do` 已负责模型调用分类，`:48` 不应再把请求预算或取消错误归成 Provider。沿模块 5 的投影结论，成功响应一次生成有序内容块和调用清单，实时回调只接文本／思考增量；工具事件仍可用于首响应计时。`remindContextBudget` 的估算错误也应与无 `Prepare` 的路径同属契约错误，不进入 Provider 重试。
- `backend/internal/engine/run/turn.go:103–126` — `finishTurn` 只凭 `ctx.Err()` 判断回合中断。子代理创建的存储失败会先令主 Run 上下文取消，再沿工具链返回存储错误（`coordinator/subagent.go:82–88`）；当前因此能写出 `TurnInterrupted`，随后又写 `RunFailed`。按本轮错误及取消原因区分失败和真实中断，保留三种 Turn 事实与事件，不改变落盘先后。

### `run/settle.go`

- `backend/internal/engine/run/settle.go:118–161`、`backend/internal/engine/run/run.go:318–331` — **Run 终态是独立的公开错误出口。** `FormatRunFailureMessage(err.Error())` 只裁剪长度，不脱敏；同一内容写进 `RunFailed`、`RunEnded` 和 `ErrorOccurred`，Wails `bindings.go:181–193` 原样投影，前端 `applySessionEvent.ts:100–116` 优先展示它。用主错误码对应的安全说明；不要按 `errors.Is` 的匹配顺序从链内挑一个次要错误来覆盖外层分类。保留明确的“子代理存储失败导致父 Run 失败”规则，诊断链留在日志。超时、契约和内部错误也不应统一显示为 `input failed`。
- `backend/internal/engine/run/settle.go:24–34,164–178` — 正常完成也对本次 Run 全量条目做两遍缺失回执扫描。`executeLoop` 只有在工具批次已经保存回执，且无调用的最后一轮及 `RunEndingStarted` 保存成功后才返回 `nil`。成功路径可跳过扫描，不另建完成状态；失败、中断和磁盘恢复仍按 `(RunID, CallID)` 补齐，补齐失败不得发布终态。
- `backend/internal/engine/run/settle.go:17–20,41–46` — 包外 `Settle` 只有 `coordinator/run.go:173`、`coordinator/subagent.go:129` 两处调用，都传固定的“启动前取消”。对外直接表达这个动作，任意 outcome/code/message 只留在包内结算路径。保留独立于执行取消的结算时限和终态刷盘。

### `run/subagent.go`

- `backend/internal/engine/run/subagent.go:13–18,65–73,101–116,233–248` — `AgentID` 同时存在于句柄和 map 键；唯一 `AttachSubagent` 调用 `coordinator/subagent.go:112–117` 原样重传预留时的 `Cancel` / `Done`，实际只新增 `Run`。预留用显式键，绑定只更新 Run 引用。`Run.ReportToParent` 的唯一调用方也已用会话、Agent、Run 三项匹配已绑定的子执行；内部 `Main()` 否决分支无可达入口。保留名额的原子检查、准备阶段的取消句柄、完成信号与交付后的引用清理。
- `backend/internal/engine/run/subagent.go:402–417` — 子代理没有最终助手条目时，会把任意模型请求的部分正文作为任务进展；最后一次失败若是摘要请求，就可能把历史压缩片段冒充子任务产出。唯一调用 `coordinator/run.go:232` 将结果投到父 Run。只从普通迭代请求提取部分回答，复用 `entry.ModelRequest.PartialText()`；保留终态原因及停止后勿重跑的说明。

### `coordinator/coordinator.go`、`coordinator/run.go`

- `backend/internal/engine/coordinator/coordinator.go:166–188,212–246,269–272` — `activeRun` 重复保存 `sessionRuntime` 的会话、项目路径和子代理集合，构造点全部传同一会话的三项值；`run(ctx, run, active)` 两处调用也总传 `active.ctx`。让句柄引用所属 runtime，并从句柄读取执行上下文。另可把 `BeginReload` 的准入与 `running.Add` 合在同一段 `mu` 内：现在 `enter()` 解锁后必须重查 `closed`，不是直接删判定。保留关闭等待登记、全局重载单飞及所有活跃主子执行检查。
- `backend/internal/engine/coordinator/run.go:44–92` — **准入检查没有绑定配置快照。** `service/session/service.go:193–202` 先解析快照，再进入协调器；若重载在会话锁等待或冷加载期间开始并完成，`:89` 只看到 `reloading == false`，仍用旧模型和工具授权启动。将快照读取绑定到真正的准入，或校验快照版本；保留跨 I/O 后的准入复查。不把配置 I/O 移入全局锁，也不改变已经启动的 Run 的冻结配置。
- `backend/internal/engine/coordinator/run.go:226–260,286–292` — 父 Run 路径用 `err = cause` 覆盖 `Execute` 返回值，后续存储故障日志可能遗漏自身结算错误；另有 `settleExecution` 和协调器各发一次存储错误通知。保留子代理存储失败与父 Run 自身提交错误两条原因，区分“已保存的失败终态”和“无法保存终态”的兜底通知，不让后者依赖 `RunEnded` 成功发布。

### `coordinator/session.go`

- `backend/internal/engine/coordinator/session.go:37–49,60–66` — 唯一注入的项目仓库 `storage/project.go:19–22` 会直接返回上下文取消，`:46` 却无条件改成存储错误；相邻会话元数据和日志加载的裸 I/O 错误反而直出，Wails 会落到内部错误兜底。按读取边界区分取消、超时、真正未找到的会话和存储失败；会话引用的项目已缺失则是另一种语义。关闭与加载交错时，`owner.Close` 的错误也不能静默丢弃，至少记录诊断。冷选择重复读元数据已记入模块 4。
- `backend/internal/engine/coordinator/session.go:100–116,131–161` — `CloseSession` 已取得待关闭的 runtime，等待后却按 ID 再查。Wails 的关闭与服务层删除都能进入此处（`bindings_session.go:176–184`、`service/session/service.go:141–147`）；两个关闭重叠时，较晚收尾者可能释放前一次关闭后重新打开的 runtime。未打开时直接返回；等待后只释放捕获的实例。保留关闭标记、锁外等待、超时重试和文件锁；不要在持有会话锁时等待 Run 退出。

### `coordinator/subagent.go`

- `backend/internal/engine/coordinator/subagent.go:80–108,118–130`、`backend/internal/engine/run/execute.go:20–24` — 子代理准备已设 `prepareCtx` 时限，`Run.Prepare` 又派生一次同限时上下文；`CreateSubagent` 失败却检查没有该时限的 `active.ctx`，因此准备超时可被归为存储失败并取消父 Run。让日志创建和准备事实写入共用一个准备时限，按该上下文解释错误，启动前确认准备仍有效。保留真正存储失败的传播、会话名额、`ValidateDelegation`、准备失败回滚及子 Run 启动后独立于父 Run 的生命周期。

### 扩展预留：待用户拍板

- `backend/internal/engine/run/compression.go:21–58`、`backend/internal/engine/run/execute.go:125–134`、`backend/internal/engine/run/turn.go:26–42`、`backend/internal/engine/run/tools.go:173–189` — 若保留模块 5 的 Hook 契约，无对应处理器时可省掉仅供观察的 UUID、事件载荷和提交上下文；`executeLoop` 的启动阶段专用时限也只服务于 `RunStarted` Hook，无处理器时直接检查原执行上下文。收窄时不得跳过正常提交、取消检查或已有事件。
- `backend/internal/engine/coordinator/run.go:26–43` — 原始输入已由 `bindings_command.go:55–62` 和 `validation.go:69–71,86` 规范化并校验。若保留 `BeforeUserInput`，只校验它实际改写的值，但应补齐现有校验漏掉的 UTF‑8 约束，并区分 Hook 自身失败与输入无效；若移除，则连同改写后的校验一起删，不另加内部输入检查。

**确认无独立实质清理项：** `backend/internal/engine/coordinator/control.go`。停止与审批入口均有真实调用；按归属定位、终态原子检查、锁外发送取消及关闭等待登记均应保留。已拍板保留的事件和两层事件模型不列为清理项。
