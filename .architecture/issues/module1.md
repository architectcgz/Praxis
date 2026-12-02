## 模块 1 / 12：后端基础概念包与事件包

已逐文件通读 19 个文件，并检索全仓调用方、Wails 映射、前端订阅和 JSONL 读写链路。以当前工作树为准；未修改文件、未运行测试、未启动服务。

### `identity/identity.go`
- `backend/internal/identity/identity.go:41` — `OperationID.String()` 无调用方。ID 本身仍由 `engine/hook/dispatcher.go:287–288`、`engine/toolexecution/executor.go:148` 等生成并传给 Hook，但没有直接调用、格式化消费或 Wails 映射依赖此方法。只删方法，保留类型和构造器。相邻的 `ReportID.String()` 不算无引用：`engine/run/subagent.go:352` 的 `%s` 会隐式调用它。

### `errorcode/code.go`
- `backend/internal/errorcode/code.go:18–22` — `wrappedError.Error()` 的 `cause == nil` 分支不可达。全仓唯一构造点是本文件 `:37`，而 `Code.Wrap` 已在 `:31–33` 对空错误返回 `nil`。删除内部兜底，保留 `Wrap(nil)` 行为和错误链。

### `pathutil/path.go`
- `backend/internal/pathutil/path.go:16–17` — `filepath.IsAbs` 已排除 `""` 和 `"."`；Wails 还有一次恒通过的 `required`：`bindings_project.go:69–73` 是 `project_path` 的唯一入口，先 `TrimSpace`、`Clean`，空白输入此时已成 `"."`（别名在 `wails/validation/validation.go:85`）。另外两处调用是 `internal/project/project.go:57` 的磁盘记录校验和 `internal/tools/apply_patch.go:362` 的写路径检查。删去重复判定和空转标签，保留绝对路径、规范形式和控制字符检查。
- `backend/internal/pathutil/path.go:30–32` — `IsWithin` 先对两端 `Clean`，而 `filepath.Rel` 内部又清理两端。全部调用点在 `internal/tools/read_file.go:221,233`、`bash.go:186,198`、`apply_patch.go:342,357,362,371,379`，传入的是已准备的路径或 OS 解析结果。只去掉外层 `Clean`；保留 `Rel` 错误、`..` 防逃逸和调用方的符号链接检查。

### `logging/logger.go`
- `backend/internal/logging/logger.go:34–59` — 写入目标的两套空值分支没有实际入口。`New` 只由 `main.go:56` 和 `Open` 调用；`Open` 只由 `bootstrap/application.go:27` 调用，沿 `main.go:50,95–98` 固定注入 `os.Stderr`。若不保留无输出启动模式，可直接构造输出目标，仍保持文件先写、控制台后写。
- `backend/internal/logging/logger.go:97–112` — `Close` 的空接收者、无文件分支和关闭后的 `file = nil` 是多余状态。全部关闭点是 `bootstrap/application.go:35,110,177`，关闭的均是成功 `Open` 后持有文件的 Logger；`main.go:56` 的启动 Logger 不调用 `Close`。保留 `mu` 和 `closed`，它们实际协调写入与关闭，而不是单纯重复 `log.Logger` 的写锁。

### `model/model.go`
- `backend/internal/model/model.go:59,154–172,188–189` — 目录保存了一整份默认 `Option`，但 `DefaultModel().DefaultChoice()` 的全部调用只有 `service/configuration/service.go:91,116`，两处都只要 `Choice`；唯一构造方是 `config/common.go:125–161`。在构造时保存 `Choice`，查询时直接返回。
- `backend/internal/model/model.go:79,172` — `Config.ReasoningLevels` 与 `Option.ReasoningLevels` 由 `config/common.go:137,150` 从同一值填充。Go 中前者仅供 `NewCatalog` 展开目录，另被 `engine/modelcall/caller.go:413–429` 随整个 `Config` 序列化进预算指纹；Wails 展示读取的是 `Option`（`bindings_configuration.go:52`）。从 `Option` 展开，运行时 `Config` 只留已选等级。
- `backend/internal/model/model.go:126–130` — `UsageTotals.Add` 对空报告重检。唯一调用 `engine/run/run.go:165–166` 只聚合本次运行的非空 `Usage`；生产的三个解码器已在发出前排除无分项报告（`provider/anthropic/decoder.go:290–318`、`openai_chat/decoder.go:145–155`、`openai_responses/decoder.go:603–613`），`engine/modelcall/caller.go:511–512` 只转存。可删聚合层重检；保留解码器及 `wails/bindings/history.go:181` 对磁盘回读的检查。

### `entry/entry.go`、`entry/model_request.go`
- `backend/internal/entry/entry.go:90–98`、`backend/internal/entry/model_request.go:49–56` — `TextContent` 和 `PartialText` 重复遍历并拼接 `TextBlock`。前者仅由 `engine/run/run.go:283`、`engine/run/subagent.go:403` 调用，后者仅由 `engine/modelcall/caller.go:356`、`wails/bindings/history.go:179` 调用。共享一个包内正文提取方法，保留两处各自选择内容来源的逻辑。
- `backend/internal/entry/model_request.go:59–69` — 唯一调用是 `engine/modelcall/caller.go:241`。该调用链使用普通 `WithTimeout`；带自定义原因的取消走 `WithCancelCause`（`engine/coordinator/coordinator.go:179`、`engine/toolexecution/executor.go:135`），其 `Err()` 是 `Canceled`。因此此链上 `ctx.Err() == DeadlineExceeded` 已被 `context.Cause(ctx)` 覆盖。保留对返回错误及取消原因的判断，去掉重复的超时探测。
- `backend/internal/entry/model_request.go:32–33` — 请求载荷与 `Entry` 信封重复保存 `RunID/TurnID`。唯一起止写入链 `engine/modelcall/caller.go:223,258,307–315` 从同一请求填两份；历史投影用外层（`wails/bindings/history.go:163–165`），磁盘读取则另外校验内层（`storage/event_codec.go:29–35`）。若清理 JSONL 结构，应统一以信封为准并安排兼容读取；这不是可直接删除的 Go 字段。

### `entry/payload.go`、`entry/tool_call.go`
- `backend/internal/entry/payload.go:86,226` — `MaxRunFailureMessageRunes` 仅在本文件 `:92–93` 使用；`decodeFields` 也只由 `decodePayloadData` 在 `:220` 调用。常量改为非导出；将单调用包装并入解码函数，保留 `DisallowUnknownFields`。
- `backend/internal/entry/tool_call.go:23–38` — `MissingToolResultEntries` 两遍都经 `Dialogue()`，遇到摘要会构造随后丢弃的文本块。全部调用方是 `engine/run/settle.go:167` 和 `storage/load.go:54`；两处都只需从 `Message.Content` 找工具声明和回执。直接筛 `Message`；保留先收集已有回执、再按声明顺序补齐的两遍逻辑。

### `timing/timing.go`
- `backend/internal/timing/timing.go:15–18,30–64` — `Span` 的 nil 和重复结束兜底没有调用路径。全部生命周期在 `engine/modelcall/caller.go:212–284`、`engine/toolexecution/executor.go:309–319`、`engine/run/compression.go:64–89`：均先 `NewSpan`，再 `Start`，仅 `End` 一次；唯一的 `FirstResponse` 调用已有 `firstResponse` 门闩。可删除 nil 分支和 `finished` 状态，让首次响应只由一处去重；保留开始、结束快照的隔离及单调时钟测量。

### `context/context.go`
- `backend/internal/context/context.go:21–29` — `ModelContextFromEntries` 唯一外部调用是 `engine/run/compression.go:22`；`ModelEntries` 唯一调用是前者 `:24`，同名的 `AgentHistory.ModelEntries` 是另一回事。合并薄包装或将筛选函数私有化。最近摘要截断由 Session 接纳及恢复负责（`engine/session/data.go:14–22`、`storage/load.go:102–123`），这里的注释不应把截断归给构造函数。

### `context/budget.go`
- `backend/internal/context/budget.go:17–47,60–76` — 同一只读历史前缀在 `Observe` 逐条 JSON 序列化并散列，随后每次命中 `Estimate` 又做一遍。唯一观察点是 `engine/modelcall/caller.go:302`，唯一估算入口是 `:391`，普通迭代由 `engine/run/compression.go:60,121,139` 多次进入。Session 借出共享的只读 Entry；可先比较锚点的 Entry 引用，同一对象直接认定未变，仅在发生替换时做内容比较或回退估算。保留请求形状和系统提示变化导致的失效。

### `context/compress.go`
- `backend/internal/context/compress.go:76–84` — 冷估算或锚点失效时，同一上下文连续被完整估算两次。`Compress` 唯一调用方 `engine/run/compression.go:60–84` 已先取预算；未命中时 `context/budget.go:57–58` 正是 `EstimatedTokens + reservedTokens`。让上游同时交付已算出的原始正文估算；锚点命中时仍区分校准值与正文值，不混用。
- `backend/internal/context/compress.go:188–192` — `toolCallKey` 重复定义已有的 `tools.CallKey`。全部使用点是本文件的保留历史、转存索引和摘要投影（`:195–219,232–282,286–296`）；`entry/tool_call.go:24–42` 已用共享键做相同的 `(RunID, CallID)` 关联。直接复用现有类型。
- `backend/internal/context/compress.go:310–343` — 摘要分片二分每次重建 `summaryContext`、串接不变前缀并重新序列化；`low == 0` 时甚至会重算刚试过的单字符候选。唯一调用是本文件 `:136`。先复用单字符候选估算；再考虑分离固定前缀与变化片段的计量，保持现有 JSON 转义和 UTF-8 分片语义。

### `agent/agent.go`
- `backend/internal/agent/agent.go:38–43,57–68` — `AgentDefinitions.List()` 全仓无调用，也未进入 Wails。`NewDefinitions` 唯一调用方 `config/agents.go:40` 传入加载函数刚创建、之后不再使用的切片；`all` 剩下的唯一读者是 `Delegatable`，由 `engine/coordinator/subagent.go:21` 每次查询重新筛选。删 `List`，装配时直接保存有序的可委派子集和 ID 索引，避免复制完整列表和反复筛选。

### `project/project.go`
- `backend/internal/project/project.go:44–45` — 同一个时间值执行两次 `UTC()`，而唯一构造方 `service/project/service.go:79` 已传 `time.Now().UTC()`。选一处转换一次，创建和更新时间共用结果。`Validate` 只在 `storage/project.go:35` 解码后调用；`ProjectArchived` 也是磁盘读取可接受的状态，不属于死代码。

### `security/security.go`
- `backend/internal/security/security.go:26–36` — `ApprovalDecision.RuleID` 在所有真实消费路径恒为 `"default"`。唯一解析方 `engine/approval/gate.go:176–179` 遇 `yolo` 立即返回；之后只有审核提示（同文件 `:202`、`review.go:75,103`）与待审批查询/事件（`gate.go:227–232,287–295`）消费。Wails 两条路径都公开 `ruleId`（`bindings_command.go:108`、`bindings.go:161`），前端也展示它（`ToolApprovals.tsx:68`）。先移除内部规则占位及审核参数；若保留 wire 兼容，在 Wails 边界填默认值，不改变审批分支或输入校验。

### `event/event.go`

**用户已确认的保留决议（优先于下列原审查建议）：**
- 保留 `TurnStarted`、`RunEnding`。
- 不合并 `TurnCompleted` / `TurnFailed` / `TurnInterrupted`。
- 保留 `event.Kind()` 在 `internal/event` 内部。
- 保留 `internal/event.Event` 与 `wails/bindings.AgentEvent` 两层。

**原审查记录：**
- `backend/internal/event/event.go:102–105,220–223` — `TurnStarted` 和 `RunEnding` 通知发出后没有状态效果。唯一生产点是 `engine/run/execute.go:173–176,202–205`；Wails 只映射空载荷（`bindings.go:102–103`）；唯一前端订阅链在 `applySessionEvent.ts:141` 原样返回。可同步下线两条通知及前端协议项；保留 `entry.TurnStarted`、`entry.RunEndingStarted` 历史事实。
- `backend/internal/event/event.go:208,263,268` — 三种 Turn 结束通知的区别只在生产侧被赋值（`engine/run/turn.go:104–111,123–126`）；Wails 都发空载荷，前端对三者只按 `turnId` 清理同一段流式输出（`applySessionEvent.ts:142–145`）。如无其他协议消费者，可合并成一个 Turn 结束通知，磁盘仍分别记录完成、失败和中断。
- `backend/internal/event/event.go:13–41,60–65,81` — 核心 `Kind` 导出及逐载荷映射只有 Wails `bindings.go:212` 消费；配置更新在 `:73–78` 提前发往独立通道，`ConfigurationUpdated.Kind()` 实际从不执行。可由 Wails 在已有的载荷投影分支中确定 wire kind，核心只保留封闭载荷类型，不改变仍在使用的事件字符串。

### `event/emitter.go`
- `backend/internal/event/emitter.go:4–18` — `Emitter` 只持有并同步转发一个固定回调。唯一构造点 `bootstrap/application.go:117`；唯一启动方 `main.go:95–98` 始终传 `desktopBindings.EmitAgentEvent`。`bootstrap/coordinator.go` 和配置服务只向各生产者注入同一个对象，没有订阅管理或排序能力。可直接注入具名函数值，去掉指针包装和无调用方的空观察者模式。

持久化专用的 `RunPrepared`、`Summary.RequestIDs`、`RunStats` / `UsageTotals` 不按死字段处理；它们虽没有对应的 UI 读取点，但仍是现行 JSONL 记录的一部分。

