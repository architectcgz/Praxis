## 模块 11 / 12：前端 Agent 输出与渲染层

已通读指定 20 个文件，核对全仓 `frontend/src/` 调用、动态类名、样式层叠及后端工具结果与历史投影。本档只记录审查结论，问题尚未修复。未修改仓库或生成绑定，未运行测试、未启动服务。

### 历史、流式输出与活动账本

**`EntryHistory.tsx`**

- `frontend/src/features/agent/output/EntryHistory.tsx:21–80` — 建历史时对同一批消息反复扫描：先索引调用和回执，再筛可见项，再为每个助手组切片提取复制文本；排序比较器还重复 `Date.parse`。唯一构建入口是 `AgentConversation.tsx:55`。每行只解析一次时间；配对与分组时复用文本提取结果，只为实际可复制的消息构造复制内容。保留请求失败插入顺序、连续助手消息的整组复制、只读到回执时的独立工具行。
- `frontend/src/features/agent/output/EntryHistory.tsx:84–105`、`frontend/src/features/agent/output/ToolCallViews.tsx:94–108` — 模块 10 已记历史回填：对话先按 Turn 找实时输出，历史逐行再找 Turn，每个工具又分别倒查开始和结果。按 **Run／Turn／Call** 一次索引实时工具事实，只把命中的记录交给历史行。保留回执落盘前的实时回填、跨页配对及已落盘正文不重显。

**`EntryView.tsx`**

- `frontend/src/features/agent/output/EntryView.tsx:34–57,101–151,165–190` — 所有消息先提取全文和工具结果块，即使对应分支不用；助手正文随后再次分组。连续工具还会为每个新块复制已累积的数组。按角色进入分支后再取所需内容，分组时直接追加到本次新建的局部数组；历史复制文本复用上游产物。保留普通工具成组、交接工具独立呈现和用户消息原文。

**`StreamingViews.tsx`、`MessageViews.tsx`**

- `frontend/src/features/agent/output/StreamingViews.tsx:61–112` — **流式账本的 key 随事件追加而变。** 尾组用 `events.length` 作 key；追加审批、开始或结果事件都会换 key，重挂原账本，丢掉用户展开状态和复制反馈。用组首工具的稳定身份标识该组。同一回合的请求查找、文本切段及工具归组也不必在每次文本增量后全量重做；先隔离未变化的工具组，再复用其解析结果。保留输出顺序、等待模型提示、失败部分输出和实时计时，不改事件种类。
- `frontend/src/features/agent/output/StreamingViews.tsx:11–17,44–59`、`frontend/src/features/agent/output/MessageViews.tsx:1–2` — `StreamingOutputView` 仅本文件渲染，`EntryView` 由 `EntryHistory.tsx:6` 直引；桶文件的唯一业务调用 `AgentConversation.tsx:7` 只取其余三个组件。直接导入 `StreamingViews`，删空转桶文件并把 `StreamingOutputView` 私有化，保留流式 Markdown 的 memo 边界。实际调用同时传入目录、跳转和两个续接标志，可收为必传。

**`ActivityLedger.tsx`、`OutputStatus.tsx`**

- `frontend/src/features/agent/output/ActivityLedger.tsx:6–28,35–65` — `ActivityTone` 无外部类型读者；`FileChanges.tsx:47–57`、`TerminalOutput.tsx:46–57`、`ToolCallViews.tsx:196–207,282–293` 四处都传图标、原工具名，并从同一 `status` 推导 `tone/open`。由账本集中派生，去掉重复传参和未用默认分支。保留非正常状态的标签、无耗时的状态回退及原生折叠；状态变化不应无条件覆盖用户刚做的展开选择。
- `frontend/src/features/agent/output/OutputStatus.tsx:4–19` — 状态芯片唯一调用 `SubagentDeck.tsx:426` 总传标签，组件的通用标签回退无实际入口；共享 `statusLabels` 仍被账本和交接条使用。全仓没有 `retrying` 工具状态生产者，只有类型与样式映射读它。可清理该档死分支，**不删**模型请求重试事实或重试次数展示。

### 工具、回执与交接

**`ToolCallViews.tsx`**

- `frontend/src/features/agent/output/ToolCallViews.tsx:14–53,114–193,339–400` — `StreamingToolCallsView` 的唯一调用总传 `pendingStatus`；三个 `ToolCard` 入口也都传该值。`ToolResultBlock` 一定传结果字符串，`pendingStatus="unknown"` 不参与实际状态判定。通用字段渲染中 `bash.timeout`、`read_file.offset/limit` 分支又被专用渲染提前截走。收紧入参、删专用路径留下的死分支；通用结构化参数的格式化复制移到点击时，不在每次渲染都序列化。
- `frontend/src/features/agent/output/ToolCallViews.tsx:254–331` — **`read_file` 行号依据请求，不依据实际返回。** 独立回执缺调用参数时回退到偏移 `0`，会把文件中段标成第一行，也丢掉结果自带的路径。`backend/internal/tools/read_file.go:78–86,107–114,208–222` 返回实际 `path/offset/limit`，越过文件末尾还会钳制偏移；`size` 是整文件大小。优先用返回定位，只有已知实际从头读取的成功正文才显示行号；区分整文件大小、当前片段和错误正文。保留字节偏移、`nextOffset` 及冻结参数。

**`toolPresentation.ts`、`ToolResultContent.tsx`**

- `frontend/src/features/agent/output/toolPresentation.ts:38–57,110–149`、`frontend/src/features/agent/output/ToolResultContent.tsx:18–39` — **解析结果被丢掉再重解析。** 顶层数组在 `presentTool` 已解码，却被对象筛选丢弃，通用视图再从原文 JSON 解析；无正文的对象先被序列化，而视图随后直接用对象。一次解码保留对象、数组、正文及原文回退，需要复制时再格式化。外层工具结果与其中的正文是两层数据，不能把正文里的任意 JSON 当作外层状态或错误字段。
- `frontend/src/features/agent/output/toolPresentation.ts:116–125`、`frontend/src/features/agent/output/ToolResultContent.tsx:4–24,41–62,79–97` — **通用转存回执丢了文件引用。** `backend/internal/tools/output_files.go:33–61` 返回 `outputFile/size/message`；取出 `message` 后不再传结构化对象，普通账本和补丁结果只剩说明，看不到路径，Bash 因另有脚注不受此问题影响。保留转存引用与说明作为独立字段。`renderResultValue` 的 `run.Result.Outcome/Status/ID` 未找到现行工具生产者，删除专属猜测，仍可按普通对象显示旧数据；顶层列表的对象元素也不应把嵌套数组强转成对象。
- `frontend/src/features/agent/output/toolPresentation.ts:67–107,152–199` — `PatchFile`、`parsePatchFiles` 无外部读者；补丁清单只有 `FileChanges.tsx:17` 消费。交接工具的多段摘要、工具列表过滤也无显示读者：`HandoffViews.tsx` 从原字段专门渲染，连等待超时拼入的 `summary` 都不读。去掉这份通用摘要计算，把等待结果放回等待条；补丁按有类型的文件记录消费，不对当前结果数组中的每项再尝试解码字符串。保留外部载荷形状校验和原文回退。

**`FileChanges.tsx`、`PatchViews.tsx`**

- `frontend/src/features/agent/output/FileChanges.tsx:17–32,58–118`、`frontend/src/features/agent/output/toolPresentation.ts:162–199` — **已成功的补丁在 Windows 也可能丢差异。** 前端用声明路径逐项 `find`，后端先 `TrimSpace`、`filepath.FromSlash/Clean`，再返回规范化路径（`backend/internal/tools/apply_patch_parse.go:108–123`、`apply_patch.go:153–201`）；斜杠形式不同就配不上。按同一结果路径规则建一次索引，同时关联移动前后路径。合并单双文件的文件头、增删指标和无差异分支，保留单文件直展、多文件逐项折叠，以及**请求预览不等于已写入**。
- `frontend/src/features/agent/output/PatchViews.tsx:1–32` — 请求补丁先拼 `diff` 字符串再拆行；其中后端明确接受的 `\ No newline at end of file`（`apply_patch_parse.go:179–200`）被当普通上下文去掉首字符并推进两侧行号。传递一次分类后的差异行，元数据行原样显示且不计行，未识别内容不截首字符。后端可按上下文重新定位 hunk（同文件 `:295–310`），声明行号不当作实际写入位置；保留新增文件编号、无定位 hunk 和可横滚区域。

**`TerminalOutput.tsx`**

- `frontend/src/features/agent/output/TerminalOutput.tsx:16–23,28–44,68–107` — 展开日志只改变显示行数，却重新规范化并拆整份输出；命令首行、是否多行、差异检测分别扫描，命中后 `PatchCommand` 又拆一次。按输入变化复用分行和差异分类；无指标时不传空 Fragment，避免账本保留空指标列。保留短命令不重复、待批准完整命令、转存路径、退出码、空白行与原文复制。搜索状态不再从提示文案反推，见联动项。

**`HandoffViews.tsx`**

- `frontend/src/features/agent/output/HandoffViews.tsx:405–505` — **等待条按旧结果形状读回执。** 只接受顶层数组并重解 `tool.content`；当前 `backend/internal/tools/subagent.go:57–62,186–205` 返回 `{status, mode, agentIds, reports}`。所以正常返回也看不到每个子代理的回执，`timed_out` 仍显示“已汇合”并打勾。直接消费已解码对象，校验 `reports` 各项一次；只有 `ready` 显示汇合，`timed_out` 明示子代理继续运行。独立回执缺调用块时用结果里的 `mode/agentIds`，保留有效跳转及异常／最终／进展区分。
- `frontend/src/features/agent/output/HandoffViews.tsx:246–397,513–546` — 委派、补充指令、汇报、取消多处把“不是 running、也不是 failed/timeout”当成功；`ToolCallViews.tsx:41–51,94–108` 确实会传 `queued/unknown`，于是尚无回执就可能显示“已派发／已投递／已接收”。用同一状态分类派生等待、成功、失败和中断，只有真实成功回执触发成功标签。错误正文优先用已确认可公开的说明，不能把 `result.error` 的裸码当说明（`backend/internal/tools/tool.go:53–65`）。保留只跳转到目录中仍活跃的子代理。
- `frontend/src/features/agent/output/HandoffViews.tsx:32–81,106–112,143–171` — `ParsedSubagentReport`、`AgentDirectoryEntry` 仅文件内使用，报告 `runId` 解析后无人读。`failure` 非空先判“失败”，压过真实的 `interrupted`；后端确实给中断报告设置原因码（`backend/internal/engine/run/subagent.go:399–422`）。按 `outcome` 显示中断；先判断报告长度再数行，折叠时算预览、展开时挂正文，不预先解析被隐藏的长 Markdown。保留报告 ID、复制和部分结果。

### Markdown、链接与复制

**`MarkdownViews.tsx`、`messageLinks.ts`**

- `frontend/src/features/agent/output/MarkdownViews.tsx:44–74`、`frontend/src/features/agent/output/messageLinks.ts:1–30` — 同一 Markdown `href` 在 `urlTransform` 和自定义链接组件分别解析，前一次只用分类，丢掉规范化结果。只做一次展示分类，将结果交给最终渲染分支；本地路径继续是不可点击的 `code`，阻断项不产生活动链接。两处调用都不传 `basePath`，可删死分支并私有化 `MessageLink` 类型。保留 `skipHtml`、非 `href` 的默认 URL 过滤、协议／控制字符检查，以及 `api/externalLinks.ts:5–9` **实际打开前**的 HTTP(S) 校验。
- `frontend/src/features/agent/output/MarkdownViews.tsx:77–175,213–217` — `extractTextContent` 无外部读者；`isDiffContent` 的两个外部调用都不传 `className`，但围栏语言识别仍有用途。检测、增删计数和逐行渲染复用一次拆行和分类；`+++`/`---` 应按真正的文件头位置和格式识别，不把以同样字符开头的源码增删行误算成上下文。保留流式 `useDeferredValue` 与 memo 边界、普通文本回退，以及表格点击时读取当前 DOM 的复制行为。

**`ThinkingDetails.tsx`**

- `frontend/src/features/agent/output/ThinkingDetails.tsx:7–33` — 流式增长时先同步替换整份思考文本；折叠后又全量清理 Markdown 标记，只取 140 字。将正文格式处理放进展开后的延迟路径，折叠只处理生成摘要所需的前缀。四星号替换不识别代码围栏，也会改写内容中的字面量；如仍需修复相邻加粗，只处理对应 Markdown 文本。沿用模块 10 对无效装饰类的清理，保留流式默认展开、历史默认折叠及手动关闭。

**`CopyIconButton.tsx`**

- `frontend/src/features/agent/output/CopyIconButton.tsx:14–33,41–49` — 连点可同时发起剪贴板操作，较早结果能覆盖较新反馈；例如一笔成功、另一笔失败时，成功图标和错误提示可以同时出现。收为同一提交反馈，串行提交或只接受当前点击的结果，并从该次成功起计算 1.6 秒。除输出层外，`features/project/ProjectOverview.tsx:37–42` 也使用此组件。保留点击时取文、剪贴板不可用时的明确提示、失败重试与定时器 cleanup；当前没有第二种写剪贴板实现，不把提示误当成备用写入路径。

### 样式

- `frontend/src/features/agent/output/conversation.css:27–29,60–62,150–159,665–668,694–741,918–947` — `.message-assistant` 的底距已由 `.message` 给出；`.message-error`、`.message-timing-status`、`.message-file-link` 无可生成的业务节点，文件链接实际返回 `code`。`entry-system-card` 只与 `entry-summary-card` 同用，前者内边距总被后者清零。`.markdown-code-diff` 的 `padding: 0` 输给 `.markdown-code-block pre`，不要连带删除独立 `.diff-code` 规则。计时排列重复项按模块 9 收到 `timing/styles.css:4–13`，对话侧只留材质和排版。GFM 任务列表类由 Markdown 依赖生成，**不是死类**。
- `frontend/src/features/agent/output/styles.css:13–15,61–76,922–933,957–988,1088–1125,1211–1270` — `.output-meta` 无读者；`.output-activity` 只出现在流式回合下，其上边距已由 `conversation.css:875–882` 清零。三组状态行的 `[open]` 选择器可以合并，保留展开悬停的优先级。文件折叠行只由 `FileChanges.tsx:93–112` 在 `.instrument` 内渲染，两套基础／覆盖规则可合成一套，保留 marker、键盘焦点和箭头。仪器域 Markdown 多条材质规则与 `conversation.css:694–741` 同值，留一个所有者即可；保留在 `global.css` 与 `theme-dark.css` 分别取值的仪器令牌、嵌套压平及减少动效规则。上层 `agent/conversation.css` 的阅读间距变量仍在消费，不动滚动容器所有权。

### 跨模块联动／待拍板

- **工具状态不再由错误文案和命令正文决定。** `toolPresentation.ts:126–145` 扫描错误码与输出的拼接文本；`TerminalOutput.tsx:32–34,54`、`ToolCallViews.tsx:204` 又解析本地提示前缀。按模块 8 使用 `timedOut`、退出码、结构化状态或稳定错误码，普通 `tool_interrupted` 不硬判取消或超时。`bash.go:93–98,134–168` 没有“搜索无匹配”字段；仅凭命令前缀、退出码 `1` 和空输出不能确认整条命令的结果。若要保留“无匹配”，明确结构化来源；否则展示真实退出码。工具输出原文仍可读，不参与程序分支。
- **报告与委派的来源。** `EntryView.tsx:81–97` 用正文协议头区分报告和指令；`backend/internal/engine/run/subagent.go:208–220,318–352` 确认两者同为 `authorKind=agent` 的用户角色消息，正文恰好符合协议头就会被错认。若调整契约，在展示投影提供报告／指令身份；不改模型所读文本。旧历史仍保留有限解码和普通指令回退。
- **历史错误与公开字段。** `EntryHistory.tsx:116–130` 确实展示回读的 `ModelRequest.Error`，按模块 7／8 在边界确认公开说明、无说明安全兜底，不在视图按文案分支；保留失败状态和部分输出。`Timing.finishedAt`、结果 `stopReason` 仍无读者，是否收窄公开投影沿用原决议；不删计时、历史身份、`turn_started`、`run_ending` 或三种 Turn 结束事件。

**确认无独立实质清理项：** `frontend/src/features/agent/output/MessageTiming.tsx`。`record/usage/running` 均有实际调用；耗时与 token 是不同悬停目标，首响应在两处详情中可见并非死字段。计时样式重复已记在 CSS 项。
