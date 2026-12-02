## 模块 2 / 12：后端配置与工具（backend/internal/config、backend/internal/tools）

已完整通读 20 个文件，按当前工作树核查全仓调用方、Wails 映射、前端展示及 JSON 读写链路。未修改任何文件，未运行测试，未启动服务。

### 配置

#### `config/agents.go`
- `backend/internal/config/agents.go:43–62,65–90` — 必需定义在加载后又分别扫描两遍；目录空白检查也没有实际入口。`readAgentDefinitions` 和 `validateRequiredAgentDefinitions` 都只由 `LoadAgentDefinitions` 调用，后者唯一调用方 `bootstrap/configuration.go:56` 传入 `dataroot.go:58` 生成的 `config/agents` 路径。读目录时顺手记录已加载的 `primary`、`delegate`，读完再报缺失；移除内部空白检查，保留目录读取、符号链接和 YAML 校验及原有错误位置。

#### `config/common.go`
- `backend/internal/config/common.go:110–120,237–252` — `validateCredentials` 逐项原样复制刚解码的映射。唯一调用方是同文件的 `LoadModels`；旧映射不再使用，而且 `Credentials()` 在 `:184–192` 还会单独投影启用 Provider 的密钥。让校验只返回 `error`，复用原映射；保留对所有配置项的校验，包括未启用的项。
- `backend/internal/config/common.go:63–75` — `ProviderCredential`、`CredentialType`、`CredentialTypeAPIKey`、`ProviderCredentials` 都只在本文件的解码和校验链使用；包外只有 `provider/router/router.go:53` 通过 `CredentialSnapshot.ProviderKey` 取密钥。收窄为包内声明，保留 JSON 字段和 `api_key` 值。

#### `config/dataroot.go`
- `backend/internal/config/dataroot.go:37–40,74–76` — 空路径兜底没有调用路径。`ResolveDataRoot` 唯一调用是同文件 `:33`，参数固定带 `.praxis`；`Initialize` 唯一调用是 `bootstrap/application.go:82`，而 `bootstrap.Open` 只由 `main.go:90–98` 把同一构造结果传入。将解析函数私有化，删除重复空值检查；保留主目录解析、文件系统根目录保护和实际建目录错误。

#### `config/models.go`
- `backend/internal/config/models.go:195–198,211–222` — `MaxOutputTokens > 0` 且严格小于 `ContextWindow` 已保证窗口为正；推理等级也已用 `seen` 完成去重，却又线性扫描默认值。两处都只经 `validateModels → validateCapabilities` 进入。删独立窗口正值判定，用 `seen` 查默认等级；不放宽配置约束。
- `backend/internal/config/models.go:234–244` — `validateBaseURL` 为检查 URL 构造整份 GET 请求，成功后的 `parsed.URL == nil` 不可达。唯一调用是同文件 `:109`；三种 Provider 在真正请求时各自构造 HTTP 请求。用 `url.Parse` 直接校验 URL，保留非空主机、协议、凭据、查询和片段约束，以及现有错误分类。

#### `config/settings.go`
- `backend/internal/config/settings.go:44–52,87–94` — 尾随 JSON 检查与 `common.go:254–262` 的 `ensureEOF` 重复；`parseProxy` 中 `url.Parse` 成功后的 `parsed == nil` 不可达。两条路径都只在 `LoadSettings` 内使用，唯一外部入口是 `bootstrap/configuration.go:48`。复用 `ensureEOF`，保留设置文件专用的 `ConfigurationError`、公开说明和原始解析错误。
- `backend/internal/config/settings.go:15–19,61–70` — `ProxyMode`、`ProxyURL` 在生成 `Proxy` 后仍留在返回值中。唯一调用方 `bootstrap/configuration.go:48,73,81` 只消费解析后的 `Proxy` 和 `ApprovalMode`；`defaults.go:21` 只写默认审批模式。让原始字段停留在解码对象，保持 `settings.json` 字段不变。

#### `config/tools.go`
- `backend/internal/config/tools.go:11–21` — `ToolSetting`、`ToolsDocument` 没有包外引用；`DefaultToolsDocument` 唯一调用是 `config/defaults.go:20`。将文件结构私有化，在默认文件构造处直接生成空的 `tools` 对象；保留对缺失对象、未知字段和缺失 `enabled` 的校验。

### 工具

#### `tools/apply_patch.go`
- `backend/internal/tools/apply_patch.go:132–134,185–187,209–217` — 目标路径已由 `parsePath` 校验为规范相对路径（`apply_patch_parse.go:65,77,92,146`），唯一执行入口又从 `engine/toolexecution/executor.go:164–178` 接收已解析的根路径。两处 `resolveTarget` 不必再检查绝对路径或在 `Join` 后调用 `Abs`；`rememberPath` 也不用再 `Clean`。保留 Windows 去重比较和实际写入范围、符号链接检查。
- `backend/internal/tools/apply_patch.go:137–163,185–199,243–251,361–379` — 新增和移动目标先由 `projectWritePath` 做 `Lstat`，随后再对同一路径 `Lstat` 判存在；已有目标则在该函数通过后，再由 `statProjectFile` 调用 `Stat` 取权限。全部路径都在 `prepareChanges`：新增、删除、更新、移动。按“必须不存在”和“必须是现有普通文件”复用各自那次检查结果；删除及移动的源删除项也无需保存 `mode`，因为 `commitChanges:266–274` 不为删除项暂存新文件。保留目标存在性、父目录、普通文件和符号链接约束。

#### `tools/apply_patch_parse.go`
- `backend/internal/tools/apply_patch_parse.go:236–258` — `operation.apply` 的错误分支对新增不可达，且更新文件被检查两次 UTF-8。全部调用是 `apply_patch.go:144` 的新增分支和 `:171` 的更新分支；后者已通过 `readProjectFile:228–241` 检查 UTF-8。让新增分支直接生成内容，更新分支调用 `applyHunks`；只在读取外部文件后检查一次 UTF-8，保留 hunk 匹配失败。
- `backend/internal/tools/apply_patch_parse.go:108–120,207–219` — `parsePath` 的四个调用点（`:65,77,92,146`）都先匹配前缀，随后又由 `TrimPrefix` 匹配一遍；`parseHunkStart` 唯一由 `parseHunk:172` 调用，`"@@"` 已被去前缀后的空字段分支覆盖。用一次前缀切分并直接传入后缀，移除 `"@@"` 特判；保留真正的补丁语法和路径校验。

#### `tools/bash.go`
- `backend/internal/tools/bash.go:78–81` — `NaN` / `Inf` 检查没有可达输入。`NewBash` 只由 `bootstrap/tools.go:23` 注册；`Timeout` 来自整数默认值或 `engine/toolexecution/executor.go:159,269–286` 的标准 JSON 解码，非有限数字无法进入准备阶段。保留显式 `null`、正值及最大超时检查，也保留执行前的普通文件和 OS 执行权限检查。
- `backend/internal/tools/bash.go:185–198` — 项目目录检查与 `apply_patch.go:341–357` 重复。两者分别只由 `runBash:111`、`applyPatch:97` 调用，共用范围判断、真实路径比较和根路径校验。提取共用的目录检查，合并时保留补丁路径现有的 `Lstat`／拒绝符号链接语义。

#### `tools/function.go`
- `backend/internal/tools/function.go:18–21,52–61` — 九个 `PrepareArguments` 回调都按值收参再返回一份；`bash.go:71`、`read_file.go:63`、`list.go:55` 和 `subagent.go:100,117,137,155,173` 只校验，只有 `apply_patch.go:53–65` 写入解析好的操作。让回调在准备阶段接收局部参数副本的指针，只返回 `error`；继续用准备完成的同一值绑定审批和执行，不重新解析。
- `backend/internal/tools/function.go:69–79` — `JSONResult` 无包外调用，全部调用在 `list.go:41,75` 和 `subagent.go:202,211`。改为包内方法，保留 `encodeSubagentResult` 对存储、取消和超时错误的传播。

#### `tools/list.go`
- `backend/internal/tools/list.go:15–27,31–50` — 两个固定定义每次调用都重新构造，包括 Schema 字节。全部消费点是 `bootstrap/tools.go:41` 的名称预留、`engine/run/run_tools.go:37` 的模型目录，以及 `NewListTools`、`NewLoadTools`（由 `run_tools.go:60,62` 逐调用绑定）。共享只读定义；每次只绑定执行回调。工具名、Schema 和 `loaded` 回执语义不变。

#### `tools/output_files.go`、`tools/output_writer.go`
- `backend/internal/tools/output_files.go:33–55` — 压缩刚转存结果，就重新解码自己写出的 JSON 取路径。`Bound` 只有 `engine/toolexecution/executor.go:250,349` 两处调用；强制转存的上游是 `engine/run/tools.go:243` 和 `compression.go:75–80`，后者马上调用 `OutputFilePath`。让转存返回已知文件引用；保留对既有回执和恢复历史的 JSON 解析。
- `backend/internal/tools/output_writer.go:39–45,54–63`、`backend/internal/tools/output_files.go:63–74` — 流式与整段转存重复实现关闭、合并错误和删除半成品。流式终结只有 `bash.go:125`；整段保存只有 `bash.go:174` 和 `output_files.go:37`。共用文件终结逻辑；流式切换到文件后可直接释放内存缓冲，`Reset` 仍保留底层容量，而后续不再使用它。

#### `tools/read_file.go`
- `backend/internal/tools/read_file.go:128–143,161–201` — 每次读取都为已经逐字符扫描过的 UTF-8 正文再建一份边界索引，并进入多轮 JSON 编码；二分完全失败后又重新编码空正文。`readFile:133` 是 `encodeBoundedOutput` 的唯一调用点，`utf8RuneEnds` 也只由它调用；若 `best < 0`，空前缀必定已试过且不合限。先试完整结果，只有超限才建索引和二分；去掉最后一次重复编码，保留字节上限和 `nextOffset`。

#### `tools/registry.go`
- `backend/internal/tools/registry.go:19–23,79–123` — 注册表先构造并排序全量定义，消费者再按名称查回实例。`List` 只有 `ConfigurableTools` 和 `SystemTools` 调用：前者唯一消费者 `config/tools.go:78–86` 写入 map，且是 `Get` 的唯一调用方；后者只由 `engine/coordinator/run.go:127`、`subagent.go:97` 取实例，最终统一在 `engine/run/run_tools.go:19–35` 排序。直接枚举所需类别的名称和实例，移除全量定义副本与往返查询；保留名称预留、冲突检查和扩展 Schema 校验。

#### `tools/tool.go`
- `backend/internal/tools/tool.go:31–33` — `CallKey.String()` 无直接或隐式调用。`entry/tool_call.go`、`engine/approval/gate.go`、`engine/toolexecution/executor.go` 都用结构体本身作 map 键；Wails 分别投影 `runId` 和 `callId`。只删方法，不改键类型。
- `backend/internal/tools/tool.go:36–49` — `Truncated` 只写不读；`SideEffect` 唯一显式读取是 `engine/toolexecution/executor.go:252–254` 原样抄回替换结果。已检查 `engine/run/tools.go:89–94,145–152,179–187`：事件和历史均不投影这两项，完整结果只传给仓库内没有实现的后置 Hook。删 `Truncated`、构造参数及 `output_files.go:54` 的清零。**`ToolResult.SideEffect` 待用户确认是否保留为后置 Hook 元数据**；仅在确认无需保留后，一并删它的赋值和复制。前端的 `nextOffset` 与“操作已执行、不要仅为取回输出而重跑”的错误说明应保留。

#### `tools/tool_set.go`
- `backend/internal/tools/tool_set.go:18–22,25–40` — `Tools()` 和 `ValidateDelegation()` 都对中间结果排序，随后必定再排一次。唯一调用点分别是 `engine/coordinator/run.go:127` 与 `subagent.go:39,97`；两处都先合并系统工具，再由 `engine/run/run_tools.go:19–35` 为模型目录统一排序。排序只留在最终组合处，委派权限检查和去重不变。

确认干净的文件（无实质清理项）：`config/defaults.go`、`config/runtime.go`、`tools/subagent.go`。

