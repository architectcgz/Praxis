## 模块 4 / 12：后端存储层

已完整通读 11 个文件，并核查全仓调用方，含接口注入、Wails 分页和恢复路径。审查期间未修改仓库，未运行测试，未启动服务。

### `codec.go`

- `backend/internal/storage/codec.go:10–19` — 为判定是否有尾随数据，第二次 `Decode` 会把尾随 JSON 解成 `any`，但结果从不使用。全部调用方是 `event_codec.go:26` 和 `project.go:32`，都传入完整字节切片。首个值解码后可从 `InputOffset()` 检查剩余字节是否全为 JSON 空白；保留首个值的错误链、未知字段拒绝和尾随数据错误。

### `event_codec.go`

- `backend/internal/storage/event_codec.go:24–36` — **模块 1 的重复字段仍在，但不是两层都校验了同一份身份。** 外层只检查 `Entry.RunID` 非空；唯一的 `ModelRequest.Validate` 调用检查内层 `RunID`、按请求种类约束内层 `TurnID/CallID`，两层不比较是否一致。`engine/modelcall/caller.go:213–223,235–258,307–317` 用同一个请求填入两层，历史展示却只读外层（`wails/bindings/history.go:163–165`）。建议新记录以外层身份为准，兼容读取携带内层副本的旧记录，并在读取边界处理两层不一致；保留请求 ID、种类、状态、回合与审核调用关系的校验。不能只删 `Validate()` 或内层字段。
- `backend/internal/storage/event_codec.go:26–30`、`backend/internal/storage/history_log.go:55–63` — 唯一读者已经用已知非空的目标 Agent ID 校验归属，单独判存储的 `AgentID == ""` 不增加约束；解码错误也连续包了两层同义上下文。可让一次归属校验同时拒绝缺失和错配，由读取点统一补充 Agent 与字节偏移，并保留原始错误链。

### `history_log.go`

- `backend/internal/storage/history_log.go:17–46` — `Append` 和 `CommitTerminal` 重复做编码、Writer 查找和成功后的 `HistoryEnd` 回填。运行期通过 `engine/session/context_entries.go:27–31` 分派，直接调用只有 `load.go:55,68` 的恢复补写。共用准备与回填，只在写入动作处分流；终态仍须在同一文件锁内追加并 `Sync`，成功前不得发布 `HistoryEnd`。
- `backend/internal/storage/history_log.go:49–69`、`backend/internal/storage/jsonl/log.go:235–240` — 底层 `hasMore` 与 `nextCursor != nil` 恒等。`Writer.ReadBackward` 经 `log.go:92–97` 只进入 `entryLog.ReadBackward`；之后才由恢复循环和 Wails 消费分页结果。底层只返回下一游标，在分页投影处派生 `HasMore`，不改前端的 `hasMore` / `nextCursor` 字段及游标语义。

### `load.go`

- `backend/internal/storage/load.go:38–125` — 恢复先单独读并解码最后一条；非终态时从文件末尾重读整个末次 Run，补写后又从新末尾重读活跃窗口。即使末条已是终态，也会被读两遍。三段只由 `Load → recoverAgent` 使用，`Load` 的唯一入口是 `engine/coordinator/session.go:48`。用同一次反向遍历分别收集“末次未结束 Run”和“最近摘要及其后条目”，用已成功提交的补写条目更新内存窗口。两个截断条件要独立：Run 的工具回执补齐可能需要摘要之前的记录。保留所读记录的损坏校验、旧到新顺序和恢复后终态刷盘。
- `backend/internal/storage/load.go:45–48` — `last.RunID == ""` 不可达：`last` 只来自 `history_log.go:49–65`，而 `event_codec.go:29–30` 已拒绝空 Run ID。删除恢复层兜底，保留带文件偏移的磁盘解码错误。

### `log.go`

- `backend/internal/storage/log.go:16–25,92–98,158–166`、`backend/internal/storage/history_log.go:11–15,73–83` — `SessionLog`、`OpenLog`、`Agents` 没有包外调用；`OpenLog` 和 `Agents` 唯一读者都是 `load.go:16–24`。对外实际由 `entryLog` 实现 `session.HistoryStore`，但生命周期方法只转发，读取还经单点 `readBackward`。收窄导出，可由一个私有会话日志对象直接实现 `HistoryStore`；保留 Agent 成员表锁、每文件 Writer 锁以及存储与执行层的接口边界。
- `backend/internal/storage/log.go:32–69,75–80,107–117` — 已有日志先为 `RecoverTail` 打开并关闭文件，再为 Writer 打开一次；新子代理日志则刚用 `O_EXCL` 创建为空文件，就走同样的恢复路径。已有文件只有 `Load → OpenLog` 进入；新文件只有 `engine/coordinator/subagent.go:82 → engine/session/subagent.go:10` 进入。已有文件可在同一句柄上恢复后交给 Writer；新建成功的空文件无需扫描尾部。保留普通文件及符号链接检查、独占创建、加载失败时关闭已取得的句柄，不在 Writer 发布后做恢复。

### `project.go`

- `backend/internal/storage/project.go:121–142` — `EnsureExists` 的 `created` 返回值无人消费。唯一调用是 `service/project/service.go:53`，显式丢弃；该流程也明确不因后续冲突或保存失败删除项目目录。接口和实现只返回 `error`，保留目录类型检查、创建失败与取消处理。
- `backend/internal/storage/project.go:83–111` — 创建查重走 `List(ctx, 0)`，完整排序后仍逐项比较，顺序无用；另一调用 `service/project/service.go:87–88 → wails/bindings/bindings_project.go:53` 才需要排序和截取。让查重消费不排序的遍历，展示仍按更新时间及 ID 排序；保留逐文件解码、目录身份匹配和查重至保存的临界区。
- `backend/internal/storage/project.go:53–80` — `Save` 唯一调用是 `service/project/service.go:80`。同一个父目录解析两次；正常路径显式关闭临时文件并重命名，随后 defer 又关闭并删除已不存在的临时路径。复用父目录；只清理仍持有的句柄和仍未发布的临时文件，保留同目录临时文件、`Sync`、关闭错误和原子替换顺序。

### `session.go`

- `backend/internal/storage/session.go:34–64` — `Create` 唯一调用方 `service/session/service.go:115–134` 已查过同一 ID；仓库再读并反序列化完整 `SessionInfo` 只为判断存在。另外 `:41` 创建目录后，`jsonl.Create` 在 `jsonl/log.go:47` 又对同一目录 `MkdirAll`。目录只创建一次；去掉预读须以原子唯一性判定为前提，并保留 `ErrRequestConflict`、已有会话的幂等语义和新建文件失败清理。不能仅凭服务层查过就删除并发冲突处理，也不能清理不属于本次创建的文件。
- `backend/internal/storage/session.go:27–30`（调用方 `engine/coordinator/session.go:37,82–89`）— 冷加载的 `SelectSession` 先读一遍 SQLite 元数据用于加载，再读一遍用于返回；热路径只读第二遍。可让冷加载直接交回本次已校验的快照；已打开会话仍读取最新元数据，不为省查询引入长期缓存或移除磁盘校验。
- `backend/internal/storage/session.go:69–89` — `ListByProject` 唯一入口是 `service/session/service.go:107–108 → wails/bindings/bindings_session.go:71`，生产装配固定传正的 `ListLimit`（`config/runtime.go:177`）。将上限放进 SQL `LIMIT`，删除 Go 层的不限量分支和手工停止条件；保留排序和每行元数据校验。
- `backend/internal/storage/session.go:136–162` — `IsEmpty` 先经 `SessionLogPath` 对主日志做 `Lstat` 并检查普通文件，随即 `Stat` 同一路径只为读长度。`IsEmpty` 只由 `service/session/service.go:172` 的退出清理使用；公开路径只由 `wails/bindings/bindings_session.go:196` 用来定位文件。共享首次检查取得的 `FileInfo`，保留 `Lstat` 对符号链接的拒绝和缺失映射 `ErrNotFound`，仍不开 Writer、不触发恢复。

### `jsonl/log.go`

- `backend/internal/storage/jsonl/log.go:183–273` — 反向分页逐条向前读取最多 64 KiB 找换行，相邻短记录反复读取、分配重叠区块，找到边界后又单独读取正文；显式游标已在 `validateCursor` 检查其前一字节，随后还再读同一字节。唯一底层入口是 `Writer.ReadBackward:154`，上游为 `storage/history_log.go:49–65` 的展示和恢复。按页复用反向扫描块，从同一缓冲切分完整记录，游标边界只检查一次。保留越界及非边界游标拒绝、未闭合尾行发现、准确字节偏移和读写互斥。
- `backend/internal/storage/jsonl/log.go:183–189` — 非正分页上限没有调用路径：恢复只用 `1` 和 `recoveryBatchSize`（`storage/load.go:13,39,80,106`），Wails 首屏使用固定正值，其他分页在 `bindings_agent.go:22–30` 已校验 `min=1`。可把正上限作为内部契约；游标是否落在实际文件边界仍必须由存储判断。
- `backend/internal/storage/jsonl/log.go:83–108` — `*os.File.Write` 已保证短写返回非空错误，手工 `writeErr == nil && n != len(data)` 不可达。回滚后还恢复文件游标，但下一次追加必先 `SeekEnd`，读取只用 `ReadAt`。调用仅为本文件 `Append` 和 `CommitTerminal`，两者的上游均由 `storage/event_codec.go:16–22` 生成带换行的记录。可去掉短写兜底、恢复游标的 `seek` 和重复的内部格式判定；保留写失败后的截断回滚、错误合并、终态刷盘及失败后的 Writer 状态。
- `backend/internal/storage/jsonl/log.go:280–308` — `RecoverTail` 逐行分配并扫描整个文件，只为找是否有未换行的最后一段。唯一调用链是 `storage/log.go:75–79`；业务 JSON 损坏另由 `history_log.go:55–63` 检查。先检查空文件或最后一个字节，仅在尾部未闭合时向前查找最后一个换行。保留原始尾部备份、备份文件和目录同步、截断后同步原文件的顺序，以及取消和读取错误。

**确认干净、无实质清理项：** `backend/internal/storage/store.go`、`backend/internal/storage/jsonl/sync_unix.go`、`backend/internal/storage/jsonl/sync_windows.go`。两个 `syncDirectory` 实现均由 `jsonl/log.go:321` 按平台选用，Windows 空实现不是死代码。
