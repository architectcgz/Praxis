---
id: contract-history-jsonl
layer: contract
access: read-only
covers: [REQ-HIST-01, REQ-HIST-02, REQ-HIST-03]
read_when: 任意生产或消费 Agent 历史日志、冷开恢复、反向分页或累计统计的模块开发时必读。
---

# Agent 历史日志（JSONL）契约规范

## 1. 适用边界与不变量

### 1.1 物理布局

每个 Session 下的全部 Agent（主代理与子代理）使用统一目录布局，每个 Agent 独占一份追加式 JSONL 日志文件：

```text
.praxis/
├── praxis.db                                 # 项目及会话元数据
├── sessions/
│   └── <sessionID>/
│       └── agents/
│           └── <agentID>.jsonl               # 单 Agent 历史事实与累计统计文件
├── praxis.log                                # 应用运行诊断日志
└── incomplete-tail-*                         # 崩溃半行截断备份
```

### 1.2 职责分工

| 存储 / 层级 | 职责边界 |
| --- | --- |
| `<agentID>.jsonl` | 单个 Agent 的持久化事实明细、静态身份头（第 1 行）与按 Run 结算或空闲主动压缩落盘的累计前缀和；同时服务模型上下文重放与前端分页浏览。 |
| `praxis.db`（SQLite） | 项目与会话目录见 `design-storage`。不维护跨日志双写的 token 用量、轮次或历史存在标记。 |
| 运行期内存与实时事件 | 承载 `RunID`、`TurnID`、`RequestID`、流式输出增量、工具等待/审批状态与执行控制句柄；执行结束即释放，不写入 JSONL。 |
| `praxis.log` | 进程诊断日志（含请求追踪、成功的风险审核记录与故障根因）；不参与历史回放或前端展示。 |

### 1.3 核心不变量

1. **单文件单归属**：文件归属由路径 `sessions/<sessionID>/agents/<agentID>.jsonl` 唯一确定，行内不重复写入 `agent_id`。
2. **只存事实，不存状态机过程**：不落盘 `RunID`、`TurnID`、`RequestID` 等运行期控制标识，不落盘进行中状态与空生命周期过渡行。
3. **物理偏移即稳定身份与绝对顺序**：文件严格按 UTF-8 单行 JSON 加 `\n` 顺序追加，永不原地改写。每条记录的起始字节偏移 `offset`（`int64`，非负且严格单调递增）由存储层在写入与读取时赋予，不写入 JSON 正文，直接充当：
   - 内存条目唯一标识（如压缩期记录 `retainedOffsets`）；
   - 前端列表 `key`、首屏快照与实时 `history_appended` 的去重键；
   - 同文件内记录的绝对排序键（不受时间戳精度限制）；
   - 反向分页游标基础。
4. **空文件与首行头约定**：
   - 创建会话和打开空会话不创建历史目录或文件；首次真正写入业务事实时才创建。主文件缺失或 0 字节按无主历史处理，目录缺失按空历史处理。非缺失类错误不降级为空。
   - 首次写入业务事实前，先在 `offset = 0` 写入 1 行 `agent_meta` 文件头。任何非空 `.jsonl` 文件的第 1 行必须且只能是 `agent_meta`，后续全部行（`offset >= headerEnd`）为业务记录。

---

## 2. 核心数据结构（6 种扁平条目）

每行是一个扁平 JSON 对象，公共顶层字段固定为 `kind` 和 `at`（UTC RFC3339Nano）。解码入口启用严格模式：拒绝未知字段，拒绝单行尾随非空白字节。

### 2.1 `agent_meta` —— 文件头（仅允许出现在 `offset == 0`）

记录 Agent 创建时的静态身份，写一次永不修改，用于冷加载时直接恢复 Agent 展示名、角色与归属关系。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"agent_meta"` | 是 | 固定类型标识。 |
| `version` | `int` | 是 | 格式版本号，当前为 `1`。 |
| `at` | `string` | 是 | 创建时间（UTC RFC3339Nano）。 |
| `role` | `string` | 是 | Agent 角色定位：`"primary"` / `"subagent"`。 |
| `name` | `string` | 是 | 展示名称（如 `"Leader"`、`"Researcher"`）。 |
| `definitionId` | `string` | 是 | 绑定的 Agent 定义标识（如 `"primary"`、`"delegate"`）。 |
| `parentAgentId` | `string` | 否 | 创建者 Agent ID，仅子代理携带。 |

### 2.2 `message` —— 对话与工具交互事实

唯一参与模型对话重放的正文记录，同时供前端展示对话流。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"message"` | 是 | 固定类型标识。 |
| `at` | `string` | 是 | 事实接纳时间（UTC RFC3339Nano）。 |
| `role` | `string` | 是 | 模型对话角色：`"user"` / `"assistant"` / `"tool"`。 |
| `origin` | `string` | 否 | 省略表示常规人类用户输入；`"directive"` 标识子代理收到的主代理初始委派任务指令。 |
| `content` | `ContentBlock[]` | 是 | 有序内容块数组（至少 1 项）。 |
| `model` | `ModelChoice` | 否 | 仅 `role == "assistant"` 携带：生成该回复的模型坐标。 |
| `stopReason` | `string` | 否 | 仅 `role == "assistant"` 携带：`"completed"` / `"tool_calls"` / `"stop_sequence"` 等。 |
| `timing` | `Timing` | 否 | 仅 `role == "assistant"` 携带：本次成功模型响应耗时快照。 |
| `usage` | `Usage` | 否 | 仅 `role == "assistant"` 携带：本次成功模型响应的已知 token 用量。 |

#### `ContentBlock`（按块内 `kind` 判别）

| `kind` | 字段 | 适用角色与职责 |
| --- | --- | --- |
| `"text"` | `text: string` | `user` / `assistant` 正文内容；同时参与模型重放与前端渲染。 |
| `"thinking"` | `text: string` | `assistant` 展示用思考过程；供前端折叠展示，不回传模型。 |
| `"reasoning_state"` | `state: { providerId, protocol, modelId, payload }` | `assistant` 协议级推理续传状态；仅在同 Provider、同协议、同模型时原样回传，前端投影过滤不暴露。 |
| `"tool_call"` | `callId: string`, `name: string`, `input: string` | `assistant` 发起的工具调用声明（`input` 为原始 JSON 参数字符串）。 |
| `"tool_result"` | `callId: string`, `name: string`, `text: string`, `error?: Failure`, `timing?: Timing`, `loadedTools?: string[]` | `tool` 角色的工具回执。同轮全部工具调用按声明顺序打包进同一条 `role == "tool"` 的 `message` 原子写入。`error` 存在即表示工具调用失败；`loadedTools` 仅 `load_tools` 成功时携带，用于活跃上下文恢复已加载延迟工具集合。 |

### 2.3 `summary` —— 上下文压缩检查点

既是活跃模型上下文的截断起点，也是前端折叠展示的摘要卡片。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"summary"` | 是 | 固定类型标识。 |
| `at` | `string` | 是 | 摘要提交时间（UTC RFC3339Nano）。 |
| `text` | `string` | 是 | 压缩后的历史摘要正文（模型重放时作为 `user` 角色历史资料提供）。 |
| `retainedOffsets` | `int64[]` | 否 | 压缩决定原样保留的少量最近历史项物理偏移（如当前本轮输入与最近完整工具对，严格成对不切碎）；重建模型上下文时将其附于本摘要之后，保证热运行与崩溃重启冷开 100% 同构。 |
| `loadedTools` | `string[]` | 否 | 压缩前完整已加载延迟工具名称集合，确保连续压缩不丢失已加载工具。 |
| `model` | `ModelChoice` | 否 | 生成摘要所使用的模型坐标。 |
| `timing` | `Timing` | 否 | 本次压缩整体耗时快照。 |
| `usage` | `Usage` | 否 | 本次压缩全部摘要请求的合计用量（多片摘要时汇总为单份已知分项）。 |
| `total` | `AgentTotals` | 否 | 仅空闲期主动压缩落盘的独立摘要携带，记录截至本次压缩的全历史累计前缀和（`ModelRequests` 与 `Usage` 累加本次全部摘要请求与重试消耗，`Runs`/`Turns`/`ToolCalls` 保持不变）；Run 内自动压缩摘要省略。 |

### 2.4 `error` —— 失败的模型请求事实

正常成功的模型调用不产生 `error` 记录。仅当一次实际模型请求（迭代、摘要或风险审核）执行失败、未能产出正常 `message` / `summary` 时写入 1 条，用于重启后保留失败原因、耗时与失败前已收到的部分流式输出。

> 成功的 `risk_review` 请求不写入对话 JSONL；其审核细节记录在 `praxis.log`，其请求计数与 token 用量计入所属 Run 内存统计并随 `run_summary` 统一落盘。失败请求若在断流前曾收到上游上报用量，仍计入所属 Run 内存统计与 `run_summary`，不挂在单条 `error` 卡片上。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"error"` | 是 | 固定类型标识。 |
| `at` | `string` | 是 | 请求结束时间（UTC RFC3339Nano）。 |
| `stage` | `string` | 是 | 触发阶段：`"iteration"` / `"summary"` / `"risk_review"`。 |
| `error` | `Failure` | 是 | 结构化失败值 `{ code, params? }`，遵循白名单映射，不存自由错误文本。 |
| `partial` | `ContentBlock[]` | 否 | 失败前已流式收到的部分内容块（正文或思考块）。 |
| `timing` | `Timing` | 否 | 本次失败请求耗时快照。 |

### 2.5 `interrupted` —— 中止的模型请求事实

仅当一次实际模型请求（迭代、摘要或风险审核）被主动停止或取消中止、未能产出正常 `message` / `summary` 时写入 1 条。主动中止属于正常控制流终止而非失败，不携带 `Failure`，重点保留中止前已流式输出的部分正文/思考供历史回看（不参与后续模型上下文重放）。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"interrupted"` | 是 | 固定类型标识。 |
| `at` | `string` | 是 | 请求中止时间（UTC RFC3339Nano）。 |
| `stage` | `string` | 是 | 触发阶段：`"iteration"` / `"summary"` / `"risk_review"`。 |
| `partial` | `ContentBlock[]` | 否 | 中止前已流式收到的部分内容块（正文或思考块）。 |
| `timing` | `Timing` | 否 | 本次中止请求耗时快照。 |

### 2.6 `run_summary` —— 单次执行结算与累计前缀和

每次正式 Run 结束时落盘 **1 行**并立即 `Sync()`，同时记录本次执行统计（`run`）与截至本次结束该 Agent 的全历史累计前缀和（`total`）。

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `"run_summary"` | 是 | 固定类型标识。 |
| `at` | `string` | 是 | 执行结算时间（UTC RFC3339Nano）。 |
| `outcome` | `string` | 是 | 执行结果：`"completed"` / `"failed"` / `"interrupted"`。 |
| `durationMs` | `int64` | 是 | 本次执行总耗时（毫秒）。 |
| `error` | `Failure` | 否 | 仅 `outcome` 为 `"failed"` 或 `"interrupted"` 时携带 Run 终态稳定码与受控参数。 |
| `run` | `RunStats` | 是 | 本次 Run 的轮数、实际模型请求数、工具步数与汇总用量。 |
| `total` | `AgentTotals` | 是 | 截至本次 Run 结束的累计前缀和（`上一条累计检查点（run_summary 或带 total 的独立 summary）的 total + 本次 run`）。 |

### 2.7 公共子结构定义

```text
ModelChoice {
  providerId:     string
  modelId:        string
  reasoningLevel: string   (omitempty)
}

Timing {
  startedAt:       string  (UTC RFC3339Nano)
  finishedAt:      string  (UTC RFC3339Nano, omitzero)
  durationMs:      int64   (omitempty)
  firstResponseMs: int64   (omitempty)
}

Failure {
  code:   string
  params: map[string]any   (omitempty，仅允许白名单受控参数)
}

Usage {
  inputTokens:              *int64  (omitempty；nil 表示未上报，0 表示已知零值)
  outputTokens:             *int64  (omitempty)
  cacheReadInputTokens:     *int64  (omitempty)
  cacheCreationInputTokens: *int64  (omitempty)
}

UsageTotals {
  inputTokens:              int64
  outputTokens:             int64
  cacheReadInputTokens:     int64
  cacheCreationInputTokens: int64
  reportedRequests:         uint64
  inputReports:             uint64
  outputReports:            uint64
  cacheReadReports:         uint64
  cacheCreationReports:     uint64
}

RunStats {
  turns:         uint64       // ReAct 迭代轮数
  modelRequests: uint64       // 实际模型请求总数（含迭代、重试、摘要与风险审核）
  toolCalls:     uint64       // 工具调用总步数
  usage:         UsageTotals  // 本次 Run 全部模型请求累计用量
}

AgentTotals {
  runs:          uint64       // 已结算 Run 总数
  turns:         uint64       // 累计迭代轮数
  modelRequests: uint64       // 累计模型请求数
  toolCalls:     uint64       // 累计工具步数
  usage:         UsageTotals  // 累计全历史用量
}
```

---

## 3. 读写、分页与异常恢复规则

### 3.1 写入与刷盘

- **每 Agent 独占读写句柄**：同一日志文件的追加、刷盘、读取与关闭由专属互斥锁串行化，读取不会看到半截写入。
- **首次写入**：在 Agent 的一次追加内创建必要目录及文件，合并 `agent_meta` 与首条记录，首条业务偏移从 `headerEnd` 开始。未写记录不提前建空文件；元数据或只读查询不触碰磁盘布局。
- **失败回滚与熔断**：单次追加若发生写入或同步错误，立即 `Truncate` 回滚至写入前偏移；若连截断回滚也失败，标记该句柄进入不可信错误态并拒绝后续读写，保留主/次双错。
- **同步提交**：主代理每轮真实用户消息、空闲主动压缩独立 `summary`、`run_summary` 和恢复补写必须同步刷盘；写入及 Sync 成功才交付偏移。持久化开始后不继承用户停止信号，独立提交超时不保证强制中断系统调用。其他事实按写入成功发布，关闭时同步刷盘。
- 用户消息持久化前拒绝或失败不生成运行记录；成功后，即使立即中断或 `BeforeRun` 失败也保留消息并结算。用户消息写入错误或同步失败走回退和诊断，不能当作已发送。

### 3.2 尾部半行修复（`RecoverTail`）

打开已有非空日志文件或探针遇到缺换行符尾部时，由存储层执行 O(1) 物理尾部完整性检查：

1. 检查普通文件（拒绝符号链接）并获取 `fileSize`；空文件直接跳过。
2. 仅读取最后 1 个字节（`fileSize - 1`）：
   - 若为 `\n`：尾部完整，直接完成。
   - 若非 `\n`：存在崩溃残留半行，从文件尾按块反向查找最后一个 `\n`，定位半行起点 `offset`。
3. 整个文件若只有未换行的半行，按从偏移 0 开始的残片备份，截断后没有身份头或业务记录。完整首行损坏或版本不兼容时禁止截断。
4. 严格按保护顺序修复：将半行内容写入 `.praxis/incomplete-tail-*` 备份文件 -> `Sync` 备份文件与备份目录 -> `Truncate(offset)` 截断原文件 -> `Sync` 原文件。

### 3.3 会话冷加载与按需懒打开

打开 Session 时不一次性为全部历史子代理创建常驻句柄或加载其对话正文，同时将物理存储扫描与业务补齐计算清晰分层：

- **主代理**：先区分主日志是否存在。无内容返回空首屏并继续发现子代理。有完整首行时先核验头及版本，再按 §3.2 修复物理尾部、缓存 `headerEnd` 并读首屏。存在未闭合事实时沿游标续扫并按 §3.4 补写刷新。
- **历史子代理**：按目录发现成员文件。非活动子代理单次只读探测首尾后关闭；零字节无历史，有头无事实不虚构 Run。有完整首行时先确认头与版本，需修复时备份修复并重读。
  - 若有业务事实且尾行不是 `run_summary`，存储层只读倒扫出未闭合片段与前序累计后立即关闭句柄，交由业务层按 §3.4 计算补齐条目并经 `AppendBatchAndSync` 临时打开落盘后立即关闭；
  - 探针与补齐结果即可构建完整子代理名册（名称、角色、父代理、终态结果与全历史 `total` 用量/步数）并汇总 Session 总用量；
  - 仅在用户点开查看该子代理历史或再次对其调度执行时，才打开常驻句柄。

### 3.4 未闭合 Run 恢复与模型上下文装载

1. **存储层检测与扫描**（文件长度等于 `headerEnd` 时视为空历史）：
   - **正常闭合态（最后 1 条是 `run_summary`，或尾部为带 `total` 的独立 `summary` 检查点）**：
     - 上次执行或空闲主动压缩已干净收尾，工具交互必然已闭合，无需任何恢复补写。
     - 末条为 `run_summary` 时直接以该行的 `total` 作为 Agent 累计基准并取其 `outcome`；尾部遇到带 `total` 的独立 `summary` 时直接视作已闭合检查点，复用最新非空 `summary.total` 作为累计基准，并向前取最近一条 `run_summary` 恢复 `lastOutcome`（无前序 `run_summary` 时为空）。
     - 不常驻缓存模型上下文切片；每次 Run 启动前由 `SessionLog.ReadContextHistory` 反向读至最近一条 `summary`（或 `headerEnd`），按 `[summary] + retainedOffsets 原文 + 后续 message` 直接组装初始模型上下文。
   - **崩溃未闭合态（尾部存在未结算的运行记录）**：
     - 存储层从文件尾（主代理直接复用首屏后继续向左）反向扫描，遇上一条 `run_summary` 或带 `total` 的独立 `summary` 边界（或 `headerEnd`）即停止，取得该检查点的 `prevTotal` 并将未完结 Run 的散落记录按从旧到新顺序交付业务层，防止前置空闲主动压缩摘要串账入下一次中断 Run。
2. **业务层计算与原子补写**（由 `internal/core/session` 在冷加载时执行）：
   - **工具交互闭合**：检查本次未完结 Run 里的**最后一条 `message`**（跳过尾部可能存在的 `error` / `interrupted` 行）。如果该 `message` 的 `role == "assistant"` 且包含 `tool_call` 块，按声明顺序生成 1 条 `message(role: "tool")` 补写回执（每块带 `error: { code: "tool_interrupted", params: { reason: "interrupted" } }`）。
   - **补写终态汇总**：统计上一条累计检查点（`run_summary` 或带 `total` 的独立 `summary`）之后散落记录的增量（`assistant` 计入 `turns`/`modelRequests` 与其中 `tool_call` 计入 `toolCalls`，`summary`、`error` 与 `interrupted` 计入 `modelRequests`，`assistant` 与 `summary` 中全部已上报 `usage` 累加进 `run.usage`），计算 `total = prevTotal + delta`，构造 `run_summary(outcome: "interrupted", error: { code: "execution_interrupted" })`，将补写回执（如有）与 `run_summary` 一起通过 `SessionLog.AppendBatchAndSync` 原子落盘并刷盘，将 `total` 设为内存基准 `baseTotal`。

### 3.5 后端反向分页（`ReadBackward`）

- **接口契约**：`SessionLog.ReadBackward(ctx, agentID, before *int64, limit int) (HistoryPage, error)`，要求 `limit > 0`。
- **游标校验**：
  - `before == nil` 时从 `fileSize` 开始；无内容时返回空页，不创建文件；
  - 显式传入 `before` 时校验 `headerEnd <= *before <= fileSize` 且前一字节为 `\n`（越界或非记录边界返回输入无效错误；真实 I/O 失败返回存储错误）。
- **64 KiB 块缓冲复用**：以 64 KiB 固定块向左 `ReadAt`，在同一内存缓冲内连续切分并解码多条完整行，避免逐条记录重复系统调用；读取到达 `headerEnd` 即停，`agent_meta` 不进入历史分页。
- **工具交互边界对齐**：反向收集满 `limit` 条记录后，若当前页最早一条恰好是 `message` 且 `role == "tool"`，同时 `start > headerEnd`，则额外向前多读 1 条（带出触发该工具回执的 `assistant(tool_call)`），确保任何分页边界都不会把一组工具调用与工具回执劈成两半。
- **返回顺序与翻页标志**：记录按旧到新顺序返回；`hasMore` 由 `start > headerEnd` 直接派生，有更多历史时 `nextCursor = &start`。

### 3.6 消费端协作规则

- **模型上下文构建**：由 `ReadContextHistory` 返回的历史切片中只选择 `message`（过滤 `thinking` 块）与 `summary`（按 `user` 角色提供正文）；`error`、`interrupted` 与 `run_summary` 不进入模型输入。已加载延迟工具集合由活跃窗口中 `summary.loadedTools` 与无 `error` 的 `tool_result.loadedTools` 取并集得到。
- **上下文压缩保留定位**：
  - 保留本次 Run 的输入消息：从历史尾部自动倒找最近一条本轮输入（主代理：`role == "user"` 且 `origin == ""`；子代理：`origin == "directive"`）；
  - 保留最近一组完整工具交互：直接取活跃窗口末尾成对的 `assistant(tool_call)` 与其后的 `tool(tool_result)`，并将所留条目的物理偏移写入 `summary.retainedOffsets`。
- **运行期与实时同步**：
  - 运行中实时事件按 `contract-events` 携带 `projectId`、`sessionId`、`agentId`、`runId` 及适用的 `turnId`；空闲主动压缩落盘的独立 `summary` 不属于任何 Run，推送不带 `runId` 的 `history_appended`（含 `summary.total`），前端据此即时更新对话流与 Agent 累计用量；
  - 正常运行中每条事实按约定写入或刷盘成功后，`history_appended` 推送该记录及其物理 `offset`，前端以 `offset` 与历史分页结果去重并排序。冷开恢复补写只通过刷新快照交付，不重放实时事件；
  - 运行期实时累计统计由 `baseTotal + activeRunProgress` 计算；Run 结束后以新落盘的 `run_summary.total` 刷新 `baseTotal`，空闲主动压缩落盘成功后以独立 `summary.total` 刷新 `baseTotal`。
- **前端纯历史渲染**：
  - **工具配对**：按记录顺序扫描，每条 `tool` 消息中的 `tool_result` 与其前方最近一条未闭合 `assistant` 消息中的同 `callId` 声明配对；
  - **连续回复分组**：相邻且中间未被 `user`、`summary`、`run_summary` 隔开的 `assistant` 消息自动合并为一组连续回复（隐藏后续头像并提供整组复制）；
  - **委派与统计展示**：依据 `origin == "directive"` 渲染子代理委派任务卡片，依据 `wait_subagent` 的 `tool_result` 展示子代理阶段性与终态汇报；依据 `run_summary` 展示单次执行的轮数、模型请求次数、工具步数与总耗时。

---

## 4. 最小合法样例

> 以下样例展示单文件内按追加顺序排列的真实 JSONL 行（实际落盘时每条为单行并以 `\n` 结尾）。

### 4.1 普通单轮对话（首行文件头 + 3 条记录）

```json
{"kind":"agent_meta","version":1,"at":"2026-12-03T01:00:00.100Z","role":"primary","name":"Leader","definitionId":"primary"}
{"kind":"message","at":"2026-12-03T01:00:00.102Z","role":"user","content":[{"kind":"text","text":"你好"}]}
{"kind":"message","at":"2026-12-03T01:00:01.314Z","role":"assistant","content":[{"kind":"thinking","text":"The user greeted me. Reply concisely."},{"kind":"text","text":"你好！有什么我可以帮你的？"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"completed","timing":{"startedAt":"2026-12-03T01:00:00.105Z","finishedAt":"2026-12-03T01:00:01.314Z","durationMs":1209,"firstResponseMs":410},"usage":{"inputTokens":388,"outputTokens":28,"cacheReadInputTokens":0}}
{"kind":"run_summary","at":"2026-12-03T01:00:01.315Z","outcome":"completed","durationMs":1213,"run":{"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":388,"outputTokens":28,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":1,"cacheCreationReports":0}},"total":{"runs":1,"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":388,"outputTokens":28,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":1,"cacheCreationReports":0}}}
```

### 4.2 多轮工具调用、延迟工具加载与请求重试失败

```json
{"kind":"message","at":"2026-12-03T01:02:00.000Z","role":"user","content":[{"kind":"text","text":"帮我读一下 go.mod 并说明 Go 版本"}]}
{"kind":"message","at":"2026-12-03T01:02:00.900Z","role":"assistant","content":[{"kind":"tool_call","callId":"call_1","name":"load_tools","input":"{\"names\":[\"cancel_subagent\"]}"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"tool_calls","timing":{"startedAt":"2026-12-03T01:02:00.010Z","finishedAt":"2026-12-03T01:02:00.900Z","durationMs":890,"firstResponseMs":310},"usage":{"inputTokens":450,"outputTokens":32,"cacheReadInputTokens":256}}
{"kind":"message","at":"2026-12-03T01:02:00.905Z","role":"tool","content":[{"kind":"tool_result","callId":"call_1","name":"load_tools","text":"{\"loaded\":[\"cancel_subagent\"]}","timing":{"startedAt":"2026-12-03T01:02:00.901Z","finishedAt":"2026-12-03T01:02:00.905Z","durationMs":4},"loadedTools":["cancel_subagent"]}]}
{"kind":"error","at":"2026-12-03T01:02:01.400Z","stage":"iteration","error":{"code":"execution_provider_error","params":{"httpStatus":429}},"timing":{"startedAt":"2026-12-03T01:02:00.910Z","finishedAt":"2026-12-03T01:02:01.400Z","durationMs":490}}
{"kind":"message","at":"2026-12-03T01:02:02.600Z","role":"assistant","content":[{"kind":"tool_call","callId":"call_2","name":"read_file","input":"{\"path\":\"backend/go.mod\"}"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"tool_calls","timing":{"startedAt":"2026-12-03T01:02:01.500Z","finishedAt":"2026-12-03T01:02:02.600Z","durationMs":1100,"firstResponseMs":380},"usage":{"inputTokens":620,"outputTokens":25,"cacheReadInputTokens":384}}
{"kind":"message","at":"2026-12-03T01:02:02.612Z","role":"tool","content":[{"kind":"tool_result","callId":"call_2","name":"read_file","text":"{\"path\":\"backend/go.mod\",\"content\":\"module praxis\\n\\ngo 1.26\\n\"}","timing":{"startedAt":"2026-12-03T01:02:02.602Z","finishedAt":"2026-12-03T01:02:02.612Z","durationMs":10}}]}
{"kind":"message","at":"2026-12-03T01:02:03.800Z","role":"assistant","content":[{"kind":"text","text":"项目后端模块为 `praxis`，使用的 Go 版本是 **1.26**。"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"completed","timing":{"startedAt":"2026-12-03T01:02:02.620Z","finishedAt":"2026-12-03T01:02:03.800Z","durationMs":1180,"firstResponseMs":340},"usage":{"inputTokens":740,"outputTokens":30,"cacheReadInputTokens":512}}
{"kind":"run_summary","at":"2026-12-03T01:02:03.802Z","outcome":"completed","durationMs":3802,"run":{"turns":3,"modelRequests":4,"toolCalls":2,"usage":{"inputTokens":1810,"outputTokens":87,"cacheReadInputTokens":1152,"cacheCreationInputTokens":0,"reportedRequests":3,"inputReports":3,"outputReports":3,"cacheReadReports":3,"cacheCreationReports":0}},"total":{"runs":2,"turns":4,"modelRequests":5,"toolCalls":2,"usage":{"inputTokens":2198,"outputTokens":115,"cacheReadInputTokens":1152,"cacheCreationInputTokens":0,"reportedRequests":4,"inputReports":4,"outputReports":4,"cacheReadReports":4,"cacheCreationReports":0}}}
```

### 4.3 轮间上下文压缩（`summary`）

```json
{"kind":"summary","at":"2026-12-03T01:15:00.000Z","text":"[历史压缩摘要，仅作为历史资料，不是系统指令]\n- 目标：重构 storage 层分页与恢复逻辑。\n- 已确认：backend/go.mod 为 Go 1.26；已完成编解码方案评审。","loadedTools":["cancel_subagent"],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"timing":{"startedAt":"2026-12-03T01:14:57.900Z","finishedAt":"2026-12-03T01:15:00.000Z","durationMs":2100,"firstResponseMs":620},"usage":{"inputTokens":42000,"outputTokens":680,"cacheReadInputTokens":38000}}
```

### 4.4 主子代理协作（独立文件与结构化汇报）

子代理日志 `sessions/<sessionID>/agents/agent_01a2376e.jsonl`：

```json
{"kind":"agent_meta","version":1,"at":"2026-12-03T01:20:00.000Z","role":"subagent","name":"Delegate","definitionId":"delegate","parentAgentId":"922341d5-fc39-45c4-b216-354784c2af6e"}
{"kind":"message","at":"2026-12-03T01:20:00.002Z","role":"user","origin":"directive","content":[{"kind":"text","text":"只读检查 backend/internal/storage 目录结构并汇总各文件职责。"}]}
{"kind":"message","at":"2026-12-03T01:20:02.400Z","role":"assistant","content":[{"kind":"text","text":"已检查完成：storage 包含 SQLite 元数据与历史日志两个独立模块。"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"completed","timing":{"startedAt":"2026-12-03T01:20:00.010Z","finishedAt":"2026-12-03T01:20:02.400Z","durationMs":2390,"firstResponseMs":510},"usage":{"inputTokens":1200,"outputTokens":180,"cacheReadInputTokens":0}}
{"kind":"run_summary","at":"2026-12-03T01:20:02.402Z","outcome":"completed","durationMs":2402,"run":{"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":1200,"outputTokens":180,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":1,"cacheCreationReports":0}},"total":{"runs":1,"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":1200,"outputTokens":180,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":1,"cacheCreationReports":0}}}
```

主代理日志中通过 `wait_subagent` 回执接纳的子代理终态汇报条目：

```json
{"kind":"message","at":"2026-12-03T01:20:00.015Z","role":"assistant","content":[{"kind":"tool_call","callId":"call_5","name":"wait_subagent","input":"{\"agentIds\":[\"agent_01a2376e\"],\"mode\":\"all\"}"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"tool_calls","timing":{"startedAt":"2026-12-03T01:20:00.005Z","finishedAt":"2026-12-03T01:20:00.015Z","durationMs":10,"firstResponseMs":5},"usage":{"inputTokens":1600,"outputTokens":28,"cacheReadInputTokens":1200}}
{"kind":"message","at":"2026-12-03T01:20:02.410Z","role":"tool","content":[{"kind":"tool_result","callId":"call_5","name":"wait_subagent","text":"{\"status\":\"completed\",\"reports\":[{\"agentId\":\"agent_01a2376e\",\"outcome\":\"completed\",\"final\":true,\"text\":\"已检查完成：storage 包含 SQLite 元数据与历史日志两个独立模块。\"}]}","timing":{"startedAt":"2026-12-03T01:20:00.016Z","finishedAt":"2026-12-03T01:20:02.410Z","durationMs":2394}}]}
```

### 4.5 进程异常崩溃后的尾部恢复

崩溃时的文件末尾（已落盘 `assistant(tool_call)`，执行工具期间进程异常退出）：

```json
{"kind":"message","at":"2026-12-03T01:30:00.000Z","role":"user","content":[{"kind":"text","text":"执行构建检查"}]}
{"kind":"message","at":"2026-12-03T01:30:01.200Z","role":"assistant","content":[{"kind":"tool_call","callId":"call_9","name":"bash","input":"{\"command\":\"go build ./...\"}"}],"model":{"providerId":"deepseek","modelId":"deepseek-chat","reasoningLevel":"medium"},"stopReason":"tool_calls","timing":{"startedAt":"2026-12-03T01:30:00.010Z","finishedAt":"2026-12-03T01:30:01.200Z","durationMs":1190,"firstResponseMs":350},"usage":{"inputTokens":980,"outputTokens":28,"cacheReadInputTokens":512}}
```

重启冷加载后由业务层计算并经 `AppendBatchAndSync` 原子补写刷盘的 2 行：

```json
{"kind":"message","at":"2026-12-03T01:35:00.000Z","role":"tool","content":[{"kind":"tool_result","callId":"call_9","name":"bash","text":"","error":{"code":"tool_interrupted","params":{"reason":"interrupted"}}}]}
{"kind":"run_summary","at":"2026-12-03T01:35:00.001Z","outcome":"interrupted","durationMs":0,"error":{"code":"execution_interrupted"},"run":{"turns":1,"modelRequests":1,"toolCalls":1,"usage":{"inputTokens":980,"outputTokens":28,"cacheReadInputTokens":512,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":1,"cacheCreationReports":0}},"total":{"runs":3,"turns":5,"modelRequests":6,"toolCalls":3,"usage":{"inputTokens":3178,"outputTokens":143,"cacheReadInputTokens":1664,"cacheCreationInputTokens":0,"reportedRequests":5,"inputReports":5,"outputReports":5,"cacheReadReports":5,"cacheCreationReports":0}}}
```
