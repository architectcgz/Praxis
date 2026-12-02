## 模块 5 / 12：后端执行引擎下层

已逐文件通读 12 个文件并核查全仓调用方，以当前工作树为准，包括 `modelcall/caller.go` 的未提交修改。审查期间未修改仓库，未运行测试，未启动服务。

### `approval/gate.go`

- `backend/internal/engine/approval/gate.go:32–41,91–107` — `RunOwner.ID()`、`SessionID()` 从未被审批包调用，归属来自 `ToolCall` 和 `EventSource`。`ForRun` 的唯一调用方是 `engine/coordinator/run.go:222–225`，返回值只交给执行器的 `Authorizer` 接口，没有其他地方命名 `RunGate`。收窄接口，将具体类型私有化；保留每次授权读取当前审批模式，以及人工决定的 Session、Agent、Run、Call 归属校验。
- `backend/internal/engine/approval/gate.go:52–69,110–129,198–220,287–297` — `RiskReview` 只包一层 `security.RiskAssessment`；唯一包外读者 `wails/bindings/bindings_command.go:95–114` 立即拆开。直接保存审核结论，以可选值区分“未审核”和“有审核结果”；实时事件和会话初始查询继续输出现有 `riskVerdict` / `riskReason`。
- `backend/internal/engine/approval/gate.go:202–209,227–246,259–301` — `RuleID` 在审核和待人工审批路径上恒为 `"default"`：`yolo` 已在 `:176–179` 返回。可删内部规则占位及审核提示中的恒定参数，若保留现有 Wails 协议，就在边界填默认值。`notifyWaiting` 唯一调用点已构造 `pendingApproval`，可复用其中的调用、参数和决定，避免再平行传一组字段。**不改变审批动作、失败兜底或等待状态。**

### `approval/review.go`

- `backend/internal/engine/approval/review.go:139–148` — `RunGate.review` 只由 `gate.go:202` 调用，但 `Caller.Do` 已在 `modelcall/caller.go:192–207,286–290,365–376` 分类；这里又逐项排除存储、契约、内部和容量错误，再为其余错误补 Provider 码。分类由模型调用边界负责；本层如需记录审核语义及尝试次数，只补上下文并保留 `%w`，不要重复猜测分类。审核失败继续阻止工具执行，不把失败视作安全。
- `backend/internal/engine/approval/review.go:151–175` — 唯一调用 `review.go:130` 在模型输出边界。`json.Unmarshal` 到 `map[string]string` 会折叠重复的同名键，所以 `len(fields) == 2` 不能兑现“恰好两键”的注释；解码后的字符串又已被 Go JSON 解码器替换为有效 UTF-8，末尾的 `utf8.ValidString(a.Reason)` 检不出原文问题。在解析时检查精确键名、重复键及字段类型，理由只裁剪并校验一次；如需拒绝原文非法 UTF-8，应在解码前检查。保留 verdict 枚举、理由硬上限和非法输出的失败处理。

### `hook/dispatcher.go`

- `backend/internal/engine/hook/dispatcher.go:19–27,61–76` — `reflect.ValueOf(registered)` 得到动态具体值，`Kind() == reflect.Interface` 分支无实际输入；`BeforeUserInput` 又同时保存 `value` 和 `event.Prompt`。保留真正可达的 typed-nil 注册检查，转换链只更新并返回 `event.Prompt`；保持注册顺序及遇错即停。唯一装配入口是 `bootstrap/application.go:118`，输入转换的唯一调用点是 `engine/coordinator/run.go:33`。
- `backend/internal/engine/hook/dispatcher.go:79–283,286–304` — 各切入点反复遍历同一份冻结列表并做类型断言，通知类还重复实现同样的错误汇总。如果保留扩展，可在注册时按切入点分组并复用通知汇总。`Start` 也可等实际有 `OperationHook` 再生成缺失的 ID；三个调用点是 `engine/run/execute.go:90`、`modelcall/caller.go:228`、`toolexecution/executor.go:302`，后两处已带 ID。保留前置否决、通知遍历全部处理器、错误链和 Scope 逆序结束的区别，不加运行期锁。

### `modelcall/caller.go`

- `backend/internal/engine/modelcall/caller.go:145–172,248–267` — **公开错误与诊断错误混用。** 重试事件直接格式化 `err`，失败请求把 `err.Error()` 写进历史；Wails `bindings.go:113–129,192–193` 和 `history.go:173–181` 直接投影这些字段，`engine/run/settle.go:142–145` 还有终态出口。与模块 3 同一条泄露链：在业务出口统一取明确允许公开的说明或安全兜底，诊断原因留在错误链和日志。完成事实写入失败仍以存储错误为主，不能随 Provider 错误一起重试。
- `backend/internal/engine/modelcall/caller.go:194–207,365–376` — 同类预算错误走了不同分类。普通迭代的唯一 `Prepare` 是 `engine/run/turn.go:144–146` 的 `remindContextBudget`，其估算失败原样返回（`compression.go:121–123,139–141`），随后被 `WrapModelError` 归成可重试的 Provider 故障；无 `Prepare` 路径却显式归为 `ErrContract`。让估算/准备边界明确归类，容量不足保留原类型，取消和超时仍按实际来源处理。`run/turn.go:48` 等上层不应再把已分类结果笼统包装一次。
- `backend/internal/engine/modelcall/caller.go:194,293–302,380–430` — 同一轮的工具目录、Schema 等先被序列化估算开销，又随整份请求形状序列化做预算键；成功观测时再算键。当前本地修改已让压缩复用 `reserved`，但 `engine/run/compression.go:60,121,139` 仍会对同形请求重复估算，追加预算提示改变的是上下文，不是工具形状。按轮复用只读的请求开销和形状键，形状变动时重新计算。另需让用量锚点明确对应**实际发送**的上下文：现在 `Observe` 用准备前的 `observationContext`，用量却来自可能追加了提示的请求。不可直接把这两份上下文视作同一份。
- `backend/internal/engine/modelcall/caller.go:77–125,274–282,478–528` — 普通迭代在 `engine/run/turn.go:51,60` 分别扫描同一份事件生成 ToolCalls 和 Blocks；文本分片还通过反复 `+=` 复制当前段。可在收集端按段累积文本，在成功迭代中一次投影所需结果。唯一的 `OnProviderEvent`（`run/turn.go:148–160`）只处理文本和思考，Usage 与工具事件不必送给它；工具事件仍可作为首次响应信号。Chat 的内容没有输出索引，校验完可跳过稳定排序；Anthropic/Responses 继续保留块顺序校验、必要的稳定排序和推理状态来源绑定。
- `backend/internal/engine/modelcall/caller.go:41–44,68–75,213–246` — 唯一构造点 `bootstrap/coordinator.go:22–30` 总注入 `Logf`，无需空日志替代；`Response.TextBytes`、`Usage` 的读者都在本文件，可私有化。开始和结束事实在同一次尝试内重复填相同归属和重试序号，可共用请求元数据，但仍保存两条独立事实，保留各自的时间、`HistoryEnd` 与实时事件。

### `session/context_entries.go`、`session/data.go`、`session/session.go`、`session/info.go`

- `backend/internal/engine/session/context_entries.go:12–31` — `CreatedAt` 的补填没有生产调用路径：普通追加统一经 `engine/run/run.go:129–134`，终态唯一调用 `engine/run/settle.go:83–87` 显式提供时间；存储恢复直接写日志，不经过此函数。时间默认值只留一个所有者；Run ID 已由同一 Run 写入链提供，不必重复检查。保留真实的取消、Agent 成员归属和提交成功后才更新活跃窗口的边界。
- `backend/internal/engine/session/data.go:13–20`、`backend/internal/engine/session/session.go:54–61` — `AgentContext.Accept` 的唯一调用是 `context_entries.go:34`，`Session.AgentContext` 的唯一调用是 `subagent.go:51`；存储恢复直接初始化 `Entries`（`storage/load.go:125`），不调用两者。收窄为包内方法，继续经绑定的 `AgentHistory` 借出只读窗口，不取消成员表锁、不增加深拷贝，也不改变最新摘要截断。
- `backend/internal/engine/session/info.go:34–41,51–57` — `NewSessionInfo` 唯一调用 `service/session/service.go:131` 已传 UTC，构造器又转换同一值两次；只转换一次。`TitleFromInput` 唯一调用 `engine/coordinator/run.go:54`，只取前 40 个字符，却先连接完整输入再分配整段 `[]rune`。可边折叠空白边取前 40 个 Unicode 字符，保持现有截断结果。
- `backend/internal/engine/session/info.go:60–73` — `SessionInfo.Validate` 唯一调用方 `storage/session.go:191–208` 是 SQLite 解码，损坏数据却带 `ErrInvalidValue`，可经 `wails/error/errors.go:57–69` 被公开成输入错误。由存储读取点分类并保留字段原因。这里的 Go 零时间检查对当前整数纳秒解码路径也不可达；不要误把 Unix 纪元等同于缺失，保留数据库必填、枚举、身份及时间先后关系的校验。

### `toolexecution/executor.go`

- `backend/internal/engine/toolexecution/executor.go:194–209` — **单工具停止可能吞掉审核记录的存储失败。** 唯一授权实现 `approval/gate.go:202–211` 特地保留 `ErrStorage`；`modelcall/caller.go:255–259` 又在独立于执行取消的提交上下文里保存终态。两者同时发生时，执行器先返回 `tool_interrupted` 回执，存储错误无法传播到 `engine/run/tools.go:74–85`。先保留存储失败，再处理停止；取消仍不得放行工具。前置工具 Hook 的否决也应按前置模型 Hook 的方式明确分类并保留错误链。
- `backend/internal/engine/toolexecution/executor.go:159–187,235–255,337–341` — 准备、执行、输出保存的任意 `err.Error()` 被拼进工具回执；`engine/run/tools.go:83–95,145–152` 随后将回执发给 Wails 并写入模型历史。内部 OS 错误、扩展错误、取消原因不应默认公开；保留明确可公开的工具参数反馈、取消分类和“不要为取回输出而重跑”的说明，原始原因单独用于诊断。`cancelReason` 的三个调用点 `:146,204,213` 都已确认 `callCtx` 取消，对 `WithCancelCause` 创建的该上下文而言 fallback 不可达；去掉 fallback 时也不要改成直接公开 `Cause().Error()`。
- `backend/internal/engine/toolexecution/executor.go:164–176,269–287` — `Execute` 唯一调用点 `engine/run/tools.go:74`。非空模型路径重复判空，路径走相对分支时 `Join` 已执行清理；尾随 JSON 检查也为永不使用的 `extra` 做了解码。每个输入值只判一次空，绝对路径才单独 `Clean`；首个对象解码后检查剩余字节。保留默认路径与必填路径区别、未知字段及尾随内容拒绝、控制字符检查和工具实际访问时的项目范围/符号链接检查；不要裁剪合法路径名的空白。
- `backend/internal/engine/toolexecution/executor.go:42–46,216–231,290–321` — `RunOwner.ID()` 无读者；`observedCall` 也只在 `Execute:216–231` 构造、调用一次，再取回它的可变 `timing` 字段。去掉无用接口方法，让现有执行观测步骤直接返回耗时，不必用单次状态对象回填。保留真正执行前发 `ToolStarted`、单调计时、Scope 结束以及授权后才能调用工具的顺序。

### 扩展预留：待用户拍板

- `backend/internal/engine/hook/events.go:13–163`、`backend/internal/engine/hook/operation.go:10–64` — 全仓未找到业务 Hook 实现。唯一装配链 `main.go:95–99 → bootstrap/application.go:118` 未注入 `Options.Hooks`，但 Run、模型请求和工具执行确实调用 Dispatcher。**这是尚未启用的扩展契约，不是无调用死代码。** 请确认是否继续保留这套公开切入点及结构化错误类型。若保留，可在无对应处理器时跳过仅供该 Hook 的 UUID、快照和提交上下文构造；核心授权、事实提交及事件发布不应取决于 Hook。
- `backend/internal/engine/hook/events.go:74–97`、`backend/internal/engine/approval/gate.go:259–285`、`backend/internal/engine/toolexecution/executor.go:189–198,250–265,323–335` — 工具 Hook 元数据语义不统一：Before 与 After 的 `Call.Arguments` 是模型原文，另带准备后的 `Arguments`（后置生产点 `engine/run/tools.go:179–187`）；Waiting 则把两者都填成准备值。若保留扩展，请确认是否同时保留原文与准备值，并明确区分；复用同一次准备产出的 JSON，不再解码。`CallResult.OperationID`、`Arguments`、`Err` 的包外用途是后置观察，`ToolResult.SideEffect` 仍待确认是否保留为该 Hook 元数据。**审批和审核需要的冻结参数、真实执行耗时及“勿重跑”回执不属于可删元数据。**

**确认无独立实质清理项：** `backend/internal/engine/session/subagent.go`。子代理登记、准备失败回滚及历史绑定仍由真实生命周期调用，不建议为去掉转发而合并其边界。
