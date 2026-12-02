## 模块 7 / 12：后端应用服务、装配启动与 Wails 边界

已通读全部 25 个文件，并追踪到 `frontend/src/` 的实际功能调用。未把生成绑定计作消费者；当前生成目录是 `frontend/bindings/`（`backend/Taskfile.yml:21–26`）。五组 Wails 服务共 19 个方法，**唯一没有前端调用的是 `StopToolCall`**。本档只记录审查结论，问题尚未修复。未修改仓库、未运行测试、未启动服务。

### `internal/service/`

**`configuration/service.go`**

- `backend/internal/service/configuration/service.go:96–127` — **重载门控早于通知发布释放。** `finish(true)` 在 `coordinator/coordinator.go:250–264` 清除 `reloading` 并结束关闭等待，之后才发模型目录和会话审批通知。不同会话页各有自己的 `/reload` 调用门闩（`useSessionPage.ts:43–47`、`useWorkspaceCommands.ts:16–32`），不能替代后端单飞；重叠请求可能让旧目录通知晚于新目录，而 `useWorkspaceData.ts:80–84` 按到达顺序覆盖。让重载登记覆盖快照发布和通知提交，不持协调器锁发送事件；保留失败时旧快照和门控释放。这与模块 6 的“Run 准入仍可能拿旧快照”是两个窗口。

**`project/service.go`**

- `backend/internal/service/project/service.go:52–62,79–89` — 唯一外部入口是 `bindings_project.go:48–93`。`LocalDirectory.EnsureExists` 明确发现路径不是目录时返回裸错误，仓库读写失败也直接上送；前者落为通用内部错误，磁盘记录校验失败反而可带 `generic.invalid_value`。按来源区分项目路径不适用、真实 OS 失败和持久化数据损坏，保留原始原因；不要在 Service 重做路径格式校验，也不要把目录操作错误一律算作入参无效。目录接口未消费的 `created` 和查重排序已记入模块 4。

**`session/service.go`**

- `backend/internal/service/session/service.go:141–151` — **删除会话没有覆盖整个操作的准入边界。** `CloseSession` 返回时已释放 runtime 和会话锁，之后才调用 SQLite 删除；并发 `SelectSession` 或 `StartRun` 可在间隙重新打开日志。删除应在同一会话关闭标记下完成，覆盖等待结束到元数据删除，不持锁等待 Run。区别于模块 6 的“较晚关闭误关新实例”；这里即使只有一次关闭调用，也有关闭与删除之间的窗口。
- `backend/internal/service/session/service.go:162–186` — 唯一调用是 `bootstrap/application.go:162` 的退出清理。时限到期后仍遍历剩余 ID、重复查询并累计同一取消错误；已删除或已不存在的 ID 也留给后续重试再查。到期即停止并保留先前失败，清除已处理的跟踪项；保留跟踪表锁及“只清理本次新建且无日志内容的会话”约束。
- `backend/internal/service/session/service.go:41–43,223–236`、`backend/wails/bindings/bindings_command.go:125–148` — `ToolApproval`、`ToolDecision`、`ToolControl` 只给下层类型另取名字，包外使用都在 Wails 投影或其接口。去掉别名；批准和拒绝可保留两个 Wails 方法，但不必再在 Service 与 Coordinator 各维持一对转发入口。归属检查、审批状态变更和关闭登记仍由后端原有边界负责。

### `internal/bootstrap/`

**`application.go`**

- `backend/internal/bootstrap/application.go:44–67,135–145` — `buildSessions` 只有一处调用，仅构造依赖字面量；`Application.Services()` 唯一调用 `main.go:104` 已通过 `Open` 的错误检查，空接收者兜底无生产路径。可内联装配、直接返回已构造的服务集。若同步收窄 `bindings.Services`，应用也不必在 `sessions` 和服务集中分别保存同一指针。
- `backend/internal/bootstrap/application.go:32–36,93–110,162–177` — 启动回滚忽略了协调器、存储和日志的关闭错误；正常关闭还可能在日志文件真正关闭前记录 `close completed`。将回滚错误作为次要原因保留，仍以原启动错误为主，不覆盖配置码和公开说明；关闭结果在资源处理后报告。`wails/app.go:122–128` 的最后一道关闭诊断应能回退到启动 Logger，否则运行 Logger 已关闭时，`logger.Close()` 本身的错误无处记录。

**`configuration.go`**

- `backend/internal/bootstrap/configuration.go:24–30,85–123` — 代理客户端缓存没有淘汰：每个不同的显式代理 URL 都留下一个客户端和一份旧代理 URL，直至退出。唯一使用方是本文件加载出的 Router；配置成功切换后，只需复用当前代理的客户端并关闭被替换客户端的空闲连接。不关闭在用连接，不让失败的重载破坏当前客户端，也不为串行配置加载另加锁。
- `backend/internal/bootstrap/configuration.go:48–62` — 启动与重载均使用同一个 `load`，对读取失败、JSON/YAML 格式错误和字段无效保留了同一 `ConfigurationError`，**不需在装配层重新分类**。公开说明有一个源头例外：`config/tools.go:53–59` 把尚未匹配注册表的任意工具键直接拼入 `Detail`；该键未经确认就随启动和重载错误上屏。由配置加载器提供安全说明，原键只留诊断，不在 Wails 对所有配置说明做二次截断或过滤。

### `wails/app.go`、`main.go`

- `backend/main.go:85–120`、`backend/wails/app.go:47–90,132–164,197–204`、`backend/wails/bindings/services.go:16–62` — **现行启动顺序不需要两阶段就绪握手。** 唯一装配先同步完成 `Startup → Open → Attach` 或 `FailStartup`，才调用 `desktop.Run()`；当前 Wails 版本在 `Run` 内启动已注册服务。`Attach` 先到、binding 等待装配、空启动 context、静态服务缺项均无生产入口；三个服务接口也只装入各自唯一的具体服务，绑定包已依赖这些包的类型。可发布一次完整启动结果，删除与实际顺序不符的等待和校验；保留失败后窗口能读取公开错误、运行期关闭拒绝新调用及宿主锁。不改 `bootstrap.Open` 的实际启动时限。
- `backend/wails/app.go:113–128,153–164` — `detach` 只封住新入口，已借出的 `context.WithoutCancel(ctx)` 不会随桌面关闭而取消；`Application.Close` 又只等协调器登记的操作。项目创建和会话创建等元数据写入不在该登记中（`service/project/service.go:52–83`、`service/session/service.go:115–138`），关闭时可与数据库关闭、空会话清理交错。把关闭等待覆盖到已受理的写操作；前台操作不应普遍剥掉取消，真正需要独立完成的 Run、终态提交和回滚仍由其各自所有者派生上下文。保留 `main.go:85–87` 的正常关闭与 `Run` 失败共用清理，以及单实例锁持有顺序。

### `wails/error/`、`wails/validation/`

- `backend/wails/error/errors.go:78–103`、`backend/wails/validation/validation.go:117–147`、`backend/wails/bindings/errors.go:7–21` — **项目校验有安全说明，却在编码出口丢失。** 校验器已经只组装字段名及受控原因；`project.invalid` 不在 `PublicInputError` 的两个允许码中，故项目名、路径错误只剩前端通用兜底。另两个码则反复遍历错误链，再通过裁剪 `err.Error()` 后缀取说明。让校验错误显式实现主码和 `PublicMessage()`，由统一出口编码；保留原诊断和日志，不扩大任意错误文本的公开范围。现有 `publicError` 按最外层分类取同一对象的说明，已编码的 `codedError` 再经过任一出口也能保留码和说明，这两点应保留。
- `backend/wails/error/errors.go:31–45,52–75` — `Coded`、`Envelope`、`Encode` 没有包外引用；纯字符串信封的 `json.Marshal` 不会走“只返裸码”的分支，可收窄实现。另一个真实分类缺口是 `PublicStartupError` 共用请求上下文兜底：`bootstrap.Open` 的启动预算耗尽时，`BindingContext` 会公开 `request_timeout`，像一次普通请求超时。把应用启动超时与请求超时区分，仍优先保留已分类的配置错误，不必新建错误码。
- `backend/wails/validation/validation.go:38–55,78–86`、`backend/wails/bindings/bindings_command.go:13–19,55–61`、`backend/wails/bindings/bindings_session.go:148–154,217–232` — Provider 标签外层 `required`、别名内的 `required/normalized` 与 `ValidConfigID` 重复；Model ID 和推理等级已裁剪，又通过通用 `id` 检查规范化。标题、项目名和 prompt 也已先裁剪，非空与非空白无需叠加。会话审批模式当前为规范化字符串和领域值各构造一个指针，可用一次规范化后的可空领域值完成校验。**只减已被同一入口覆盖的判定**：保留原样接收的资源 ID 规则、控制字符拒绝、正文 UTF-8/字节上限与 `null` 表示继承。项目路径空值冗余已记入模块 1。

### `wails/bindings/`

- `backend/wails/bindings/bindings_agent.go:22–31` — 唯一前端分页调用 `api/agents.ts:51–52 → useAgentData.ts:33` 硬编码 `limit: 50`，与后端默认页长重复。前端没有独立页长需求时使用后端默认值，保留对显式页长的上下限校验。另有真实误分类：`storage/jsonl/log.go:243–255` 的越界游标和非记录边界返回裸错误，当前按内部故障展示。让掌握文件边界的读取点区分无效游标和实际读取失败；Wails 不再查文件，仍保留非负校验。
- `backend/wails/bindings/bindings_configuration.go:23–37,49–66`、`backend/wails/bindings/agent_events.go:33–37`、`backend/wails/bindings/bindings.go:74–79` — `GetModels` 与配置事件维护两份同形 DTO、两处相同投影；真实消费者 `api/models.ts:17–27` 已把二者当作同一目录。共用公开目录类型和投影，继续只映射显示字段，不发送 `model.Config`、路由或凭据。空列表保持 `[]`。
- `backend/wails/bindings/bindings.go:105–128,198–210`、`backend/wails/bindings/history.go:93–113,150–185` — 模型活动在实时和回读各装配一次同形 `ModelRequestActivity`，字段容易漂移；普通消息投影也已拿到具体 `Payload`，随后又用 `Dialogue()` 重判类型。复用活动 DTO 的公共投影，直接消费已匹配的消息或摘要载荷。保留外层 Run/Turn 归属、`historyEnd` 去重、运行中无 `Result`、回读用量校验及 opaque 推理状态不出边界。
- `backend/wails/bindings/history.go:173–181` — **修复新写入还不能覆盖历史错误文本。** 分页把磁盘中的 `ModelRequest.Error` 原样交给 `EntryHistory.tsx:116–130`，不经过 `PublicError`。模块 3/5 已记新记录的原始 Provider 错误生产链；旧记录没有公开来源标记，不能假定其中字符串安全。回读对无法确认来源的错误用安全兜底，保留结构化状态和正常部分输出，不把整个工具或消息正文当作错误脱敏。
- `backend/wails/bindings/bindings_command.go:95–114`、`backend/wails/bindings/bindings.go:150–165` — 待审批快照与实时通知手填两次同一个 `ToolApproval`。`api/sessions.ts:44–54` 和 `applySessionEvent.ts:38–45` 最终都交给 `parseToolApproval`。共用公开投影，保留批准/拒绝必需的四项身份、冻结参数和实际展示的审核字段；`RuleID` 的默认值问题已记入模块 5。

### 对外契约／扩展预留：待用户拍板

- **单工具停止。** `backend/wails/bindings/bindings_command.go:48–53,151–166` 是唯一孤儿绑定。`frontend/src/api/commands.ts:15–51` 和 `useRunControl.ts:10–25` 只提交 Run 停止或审批决定；全仓排除生成物后，单工具停止只有 `bindings/services.go:32 → service/session/service.go:235–237 → coordinator/control.go:63–70 → toolexecution.Executor.StopCall`。若不再提供该能力，可连同 `ToolCancelRequest` 和仅服务它的活跃单调用索引、停止原因分支一并清理；**不删批次／Run 取消、审批归属检查或中断回执**。若保留，则明确列为未接入的能力，不当作已被产品使用。
- **只写不消费的公开字段。** `bindings_command.go:22–24,81` 的 `StartRunResponse` 被 `useRunSubmission.ts:38` 整体忽略；`bindings_project.go:22–33,87–92` 的创建响应只消费 `projectId`（`NewProjectDialog.tsx:57–62`），列表 `state` 不被 `projectGroups.ts:4–11` 读取；`bindings_session.go:19–34,43–46,55–59` 的创建响应只消费 `sessionId`（`useSessionCommands.ts:43–49`），此外列表 `createdAt`、详情 `createdAt/updatedAt`、审批模式 `sessionId` 当前无业务读者；列表 `updatedAt` 和标题变更事件的时间仍被排序与展示消费。确认不保留旧 wire 契约后再删字段，不删领域记录和时间事实。
- **只写不消费的事件／历史字段。** `agent_events.go:76–83` 的 `parentAgentId/parentRunId/callId` 在 `frontend/src/api/events.ts:23` 有声明，但 `applySessionEvent.ts:56–76` 只读名称、创建时间和消息；交接卡片从已配对的工具回执读取子代理身份。`history.go:40–44,55–72` 的 `Timing.finishedAt`、`ModelRequestActivity.turnId`、`ModelRequestResult.stopReason` 也无实际读者；实时路由用事件信封 `turnId`，历史请求去重用 `requestId/historyEnd`，计时展示用开始时间和实测耗时。若收窄 DTO，同步前端声明和生成绑定；保留核心事件、父子关联及磁盘模型停止原因。
- **装配扩展。** `backend/internal/bootstrap/application.go:69–75,112–118` 的 `Options.Tools`、`Options.Hooks` 在唯一入口 `main.go:95–99` 均未注入。Hook 沿用模块 5 的待定决议；工具扩展也是未使用的装配入口，不是已启用的能力。若不保留，才连同 `bootstrap/tools.go:13,32` 的扩展参数清理；内置工具注册、名称冲突检查及必要 Schema 边界不受影响。

**确认无独立实质清理项：** `backend/internal/bootstrap/coordinator.go`；`backend/wails/bindings/reveal_file_other.go`、`reveal_file_windows.go`；`backend/instance_unix.go`、`instance_windows.go`。`RevealSessionFile` 有 `ProjectsPanel.tsx:251 → useSessionCommands.ts:114–118 → api/sessions.ts:62` 的真实调用，两个平台实现与单实例实现均非死代码。已拍板保留的两层事件、`event.Kind()` 和全部 Turn 事件不列为清理项。
