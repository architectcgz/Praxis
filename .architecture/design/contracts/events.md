---
id: contract-events
layer: contract
access: read-only
covers: [REQ-WS-02, REQ-WS-03, REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-TOOL-03, REQ-COLLAB-02, REQ-HIST-01]
depends: [contract-history-jsonl, contract-error-protocol]
read_when: 任意生产、投影或消费上游模型 SSE 流事件，或后端向宿主/前端推送的实时业务事件时必读。
---

# 事件协议契约（`events`）

本契约统一定义 Praxis 内外两层正交事件协议：
1. **上游模型流事件（`provider.StreamEvent`）**：三大模型协议（OpenAI Chat / OpenAI Responses / Anthropic）原始 SSE 帧解码后的后端内部统一流事件，仅供 `internal/modelcall` 的流式请求器消费；
2. **业务推送事件（`core.Event`）**：由 Go 核心业务层发射，经 `backend/sdk` 向宿主推送（桌面端映射至 Wails 事件通道，未来移动端直接投递至 Flutter SDK 回调）。

---

## 1. 适用边界与不变量

### 1.1 上游 Provider SSE 流不变量（纯后端内部）
- **单次尝试语义**：每次 `Provider.Stream(ctx, req)` 与 `Provider.Complete(ctx, req)` 只发起一次上游 HTTP 请求，正式运行的重试由 Run 调用 `modelcall.Retry` 控制；独立标题生成不重试。
- **协议隔离与脱敏**：三套解码器在边界立刻将上游 HTTP/SSE 异常归一为遵循 `contract-error-protocol` 的 `core.Error`（`execution_provider_error` / `execution_contract_error` + 受控 `httpStatus`/`reason`），**严禁把上游原始响应正文带入事件或错误链展示层**。
- **顺序与隐私保护**：`OutputIndex *int` 保留协议内容块原始顺序，供组装 `core.Message.Content`；`reasoning_state` 仅限后端同源模型续传，**严禁投影至客户端事件**。
- **背压与生命周期闭合**：采用有界缓冲通道（默认 16）、单帧字节上限（2 MiB）与流空闲超时（1 分钟）；`complete` 与 `error` 互斥且至多发送 1 次，其后必关闭通道；调用方提前停止消费必须取消 `ctx` 并排空通道直至关闭，防止连接与协程泄漏。

### 1.2 业务推送事件不变量（`core.Event` -> `sdk` -> 宿主）
- **事件归属**：Coordinator 在提交期发未启动终态；正式 Run 的 `Emit` 绑定 `(ProjectID, SessionID, AgentID, RunID)`，子包只接收具体回调。Session 发已写入的历史及审批更新；SDK 手动改名与 Naming 自动改名发同一种标题事件。宿主负责对外投影。
- **非持久化与持久化事件分工**：
  - 实时流式事件（`text_delta`、`thinking_delta`、`tool_call`、`tool_result` 等）只表达运行期瞬态进度，**不保证已落盘**；
  - `history_appended` 在 `history.SessionLog` 成功追加并取得物理偏移后发射，真实用户输入与终态还必须先 Sync。写入失败不发。
- **单一静态强类型事件通道红线**：
  - Wails 桌面端通过 `application.RegisterEvent[SessionEventEnvelope]("praxis:session_event")` 注册唯一静态强类型事件通道，由 `wails3 generate bindings` 自动生成前端事件载荷类型；
  - 信封必含 `projectId` 与全局唯一 `sessionId`。一个全局监听按 `sessionId` 分派给页签；目录按两级坐标独立接收标题更新，不以页签在线为前提。
- **安全载荷边界**：事件载荷严禁携带 `SystemPrompt`、内部可变 `Run`、完整模型配置、API Key、`reasoning_state` 或自由文本 `PublicMessage`；全部失败字段统一采用 `core.Failure { code, params? }`。仅 `input.rejected` 可携带 `contract-error-protocol` 规定的受控纯文本提示。
- **提交回执与事件独立到达**：RPC 只返回 `{runId}`。关联同次提交的事件可先于回执，按 RunID 关联或缓冲；晚到回执不得覆盖已运行或已结束状态。历史按 Agent 与物理偏移去重，不能因尚未收到 `run_started` 丢弃输入。
- **主任务互斥终态**：接纳前拒绝只有 RPC 错误。接纳后若用户输入未提交，只有 `run_not_started`；否则 `history_appended(user) -> run_started -> 后续事件 -> run_ended 或 run_exited_uncommitted`。正常可投递时每次接纳只发一种终态；冷恢复不重放实时事件。

---

## 2. 第一层：上游模型 Provider SSE 流事件（`provider.StreamEvent`）

### 2.1 结构定义

```go
type StreamEvent struct {
	Kind           StreamEventKind
	Text           string
	ToolCall       ToolCall              // { ID, Name, Arguments(原文) }
	Usage          core.Usage            // 零值表示未上报；各 *int64 分项以 nil 与 &0 区分未知与零值
	StopReason     StopReason
	Err            error                 // 已归一为 core.Error
	ReasoningState *core.ReasoningState  // 仅后端同源续传，不向前端暴露
	OutputIndex    *int                  // 协议内容块原始顺序
}
```

### 2.2 全部 7 种流事件

| `Kind` | 有效字段 | 职责与消费规则 |
| --- | --- | --- |
| `text_delta` | `Text`, `OutputIndex?` | 助手正文增量；流式消费期间经增量回调转发为 `core.Event(text_delta)` 并累加组装 `ContentBlock(text)` |
| `thinking_delta` | `Text`, `OutputIndex?` | 展示用思考增量；流式消费期间经增量回调转发为 `core.Event(thinking_delta)` 并组装 `ContentBlock(thinking)`，不回传模型 |
| `reasoning_state` | `ReasoningState`, `OutputIndex?` | 协议级推理状态密文/载荷；由协议解码器在解码边界绑定 `providerId/protocol/modelId` 后写入历史，绝不转发客户端 |
| `tool_call` | `ToolCall`, `OutputIndex?` | 完整工具调用声明（`Arguments` 保留原始 JSON 字符串）；组装 `ContentBlock(tool_call)` 并经增量回调转发 `core.Event(tool_call)` |
| `usage` | `Usage` | 单次请求中上游上报的 Token 用量；流内多次上报由归并器按分项累加/覆盖，保留未知与零值区别 |
| `complete` | `StopReason` | 本次模型流正常结束；驱动组装完整响应供上层落盘 `history.Message` |
| `error` | `Err` | 本次模型流异常中断或协议违背；驱动保留已收到的 `partial` 内容块与 `usage`，交由业务观测层按失败/中止分别落盘 `ModelRequestError` / `ModelRequestInterrupted`（已上报 `usage` 汇入 Run 统计）并由外层重试包装决定是否重试 |

### 2.3 统一 `StopReason` 枚举（8 种）

`completed` | `tool_calls` | `truncated` | `filtered` | `paused` | `refused` | `stop_sequence` | `unknown`

---

## 3. 第二层：后端向宿主 / 前端推送的业务事件（`core.Event`）

### 3.1 统一事件信封

```go
// Go 核心与 SDK 内部结构（backend/core）
type EventSource struct {
	ProjectID string // 必填，定位所属项目
	SessionID string // 必填，绑定所属会话通道
	AgentID   string // 会话级元数据事件留空；Agent/Run/Turn 事件必填
	RunID     string // Run 及以下事件必填
	TurnID    string // Turn 内流式与工具事件必填
}

type Event struct {
	Source  EventSource
	Payload EventPayload
}
```

```json
{
  "projectId": "<required>",
  "sessionId": "<required>",
  "kind": "<event_kind>",
  "agentId": "<optional>",
  "runId": "<optional>",
  "turnId": "<optional>",
  "data": { }
}
```

### 3.2 全部 21 种业务事件全表

下表身份列仅列出 `projectId`、`sessionId` 之外的必填或可选坐标。

#### 分组 A：会话元数据事件（2 种）

| `kind` | 信封必填身份 | `data` 载荷字段 | 触发时机与消费语义 |
| --- | --- | --- | --- |
| `session_title_changed` | 无 | `title: string`, `updatedAt: string` | 普通、智能或手动改名实际写入后更新目录与页签；冲突不发 |
| `session_approval_updated` | 无 | `globalMode: ApprovalMode`, `sessionMode?: ApprovalMode`, `effectiveMode: ApprovalMode` | 会话切换审批覆盖或恢复继承全局时推送；同步输入区有效审批模式 |

#### 分组 B：已持久化历史交付事件（1 种）

| `kind` | 信封必填身份 | `data` 载荷字段 | 触发时机与消费语义 |
| --- | --- | --- | --- |
| `history_appended` | `agentId`，运行中还须 `runId` | `entries: HistoryEntry[]`（每条含物理 `offset`，已过滤 `reasoning_state`） | 严格在 `SessionLog.Append` / `AppendAndSync` 写盘成功后发射；前端将定稿消息、工具回执、摘要、失败尝试及 `run_summary` 按 `offset` 去重并绝对排序插入正式对话列表 |

#### 分组 C：Run 生命周期与 Agent 状态事件（5 种）

| `kind` | 信封必填身份 | `data` 载荷字段 | 触发时机与消费语义 |
| --- | --- | --- | --- |
| `run_not_started` | `agentId`, `runId` | `error: Failure` | 输入被拒、取消、超时、关门或写入失败；解除提交态、保留草稿，不结算、不计次、不调用 AfterRun |
| `run_started` | `agentId`, `runId` | `startedAt: string` | 主任务在用户输入同步提交事件后、AfterUserInput 和 BeforeRun 前发出；从此计时，提交阶段不计入 |
| `run_ended` | `agentId`, `runId` | `startedAt: string`, `endedAt: string`, `durationMs: int64`, `state: AgentState`, `outcome: string`, `error?: Failure`, `run: RunStats`, `total: AgentTotals` | 终态 `run_summary` `AppendAndSync` 成功后发射；清除该 Run 流式草稿与残余待审批，刷新 Agent 状态与 `baseTotal`；旧 Run 晚到事件不得覆盖新 Run |
| `run_exited_uncommitted` | `agentId`, `runId` | `state: AgentState`, `error: Failure`（`execution_storage_error`） | 终态 `run_summary` 写盘失败时发射，随后完成收尾并释放槽位；立即解除前端运行态、清除流式草稿并醒目标注“终态未确认落盘”，**绝不伪造 `run_ended`** |
| `agent_state_changed` | `agentId`, `runId` | `state: AgentState`（`executing` / `waiting`） | Agent 在执行中与等待外部操作（如人工审批/工具运行）间切换时发射 |

#### 分组 D：子代理协作事件（2 种）

| `kind` | 信封必填身份 | `data` 载荷字段 | 触发时机与消费语义 |
| --- | --- | --- | --- |
| `subagent_started` | `agentId`, `runId` | `name: string`, `definitionId: string`, `createdAt: string`, `parentAgentId: string`, `parentRunId: string`, `callId: string`, `initialHistory: HistoryEntry[]` | 子 Run 登记完成、输出开始前发射；在子代理总览面板登记成员并展示初始委派指令 |
| `subagent_released` | `agentId`, `runId` | `{}` | 子 Run 结束且从活跃集合释放时发射；若前端未选中该子代理则释放其临时流态正文（持久化历史可按需懒加载） |

#### 分组 E：运行期流式活动与主代理审批事件（11 种）

| `kind` | 信封必填身份 | `data` 载荷字段 | 触发时机与消费语义 |
| --- | --- | --- | --- |
| `turn_started` | `agentId`, `runId`, `turnId` | `{}` | 新一轮 ReAct 回合开始时发射；客户端初始化该 `turnId` 临时流式容器并展示等待态 |
| `turn_ended` | `agentId`, `runId`, `turnId` | `status: "completed" \| "failed" \| "interrupted"` | 回合结束时发射（成对闭合 `turn_started`）；移除该 `turnId` 的临时流式草稿，由此前已推送的 `history_appended` 定稿记录无缝接替 |
| `model_request_started` | `agentId`, `runId`, `turnId?` | `requestId: string`, `stage: "iteration" \| "summary" \| "risk_review"`, `retryCount: int`, `model: ModelChoice`, `startedAt: string` | 发起单次模型请求（含重试、摘要或风险审核）时发射；展示实时阶段状态，重试开始时清除前次尝试的临时错误提示 |
| `model_request_ended` | `agentId`, `runId`, `turnId?` | `requestId: string`, `stage: string`, `status: "completed" \| "failed" \| "interrupted"`, `retryCount: int`, `timing?: Timing`, `usage?: Usage`, `error?: Failure` | 单次模型请求结束时发射（成对闭合 `model_request_started`）；实时刷新运行中 `activeRunProgress` 统计及单次尝试失败原因 |
| `text_delta` | `agentId`, `runId`, `turnId` | `text: string` | 转发上游正文增量至临时流式区 |
| `thinking_delta` | `agentId`, `runId`, `turnId` | `text: string` | 转发上游展示用思考增量至临时流式区 |
| `tool_call` | `agentId`, `runId`, `turnId` | `callId: string`, `name: string`, `input: string` | 收到模型完整工具声明时发射；流式区立即呈现待处理工具卡片 |
| `tool_started` | `agentId`, `runId`, `turnId` | `callId: string`, `timing: Timing` | 工具通过权限与审批门控真正开始执行时发射；区分“待审批”与“执行中” |
| `tool_approval_required` | `agentId`, `runId`, `turnId` | `callId: string`, `name: string`, `input: string`（冻结原文）, `action: ApprovalMode`, `riskVerdict?: string`, `aiRiskReason?: string` | **仅主代理触发**：需人工确认时发射；前端完整展示冻结命令或补丁差异，`aiRiskReason` 明确标注为 AI 风险提示纯文本，不参与程序分支 |
| `tool_approval_resolved` | `agentId`, `runId`, `turnId` | `callId: string` | 审批完成、拒绝或随 Run 取消失效时发射；前端立即移除对应待审批卡片 |
| `tool_result` | `agentId`, `runId`, `turnId` | `callId: string`, `name: string`, `text: string`, `error?: Failure`, `timing?: Timing` | 单个工具执行完毕时立即发射；实时更新流式工具卡片状态（严格依据结构化 `error` 渲染，整组回执随后原子写入并随 `history_appended` 固化） |

---

## 4. 最小合法样例

**接纳后未启动（独立示例）**：

```json
{"projectId":"project_1","sessionId":"sess_1","kind":"run_not_started","agentId":"primary_1","runId":"run_0","data":{"error":{"code":"input.rejected","params":{"message":"请检查敏感信息后再提交。"}}}}
```

**1. 正常单轮对话的典型客户端事件序列（静态通道 `praxis:session_event`，均归属同一 `sessionId`）**：

```json
{"projectId":"project_1","sessionId":"sess_1","kind":"history_appended","agentId":"primary_1","runId":"run_1","data":{"entries":[{"offset":128,"kind":"message","at":"2026-12-05T00:00:00.099Z","role":"user","content":[{"kind":"text","text":"你好"}]}]}}
{"projectId":"project_1","sessionId":"sess_1","kind":"run_started","agentId":"primary_1","runId":"run_1","data":{"startedAt":"2026-12-05T00:00:00.100Z"}}
{"projectId":"project_1","sessionId":"sess_1","kind":"turn_started","agentId":"primary_1","runId":"run_1","turnId":"turn_1","data":{}}
{"projectId":"project_1","sessionId":"sess_1","kind":"model_request_started","agentId":"primary_1","runId":"run_1","turnId":"turn_1","data":{"requestId":"req_1","stage":"iteration","retryCount":0,"model":{"providerId":"deepseek","modelId":"deepseek-chat"},"startedAt":"2026-12-05T00:00:00.105Z"}}
{"projectId":"project_1","sessionId":"sess_1","kind":"text_delta","agentId":"primary_1","runId":"run_1","turnId":"turn_1","data":{"text":"你好！"}}
{"projectId":"project_1","sessionId":"sess_1","kind":"model_request_ended","agentId":"primary_1","runId":"run_1","turnId":"turn_1","data":{"requestId":"req_1","stage":"iteration","status":"completed","retryCount":0,"timing":{"startedAt":"2026-12-05T00:00:00.105Z","finishedAt":"2026-12-05T00:00:00.900Z","durationMs":795},"usage":{"inputTokens":120,"outputTokens":12}}}
{"projectId":"project_1","sessionId":"sess_1","kind":"history_appended","agentId":"primary_1","runId":"run_1","data":{"entries":[{"offset":240,"kind":"message","at":"2026-12-05T00:00:00.901Z","role":"assistant","content":[{"kind":"text","text":"你好！"}],"stopReason":"completed"}]}}
{"projectId":"project_1","sessionId":"sess_1","kind":"turn_ended","agentId":"primary_1","runId":"run_1","turnId":"turn_1","data":{"status":"completed"}}
{"projectId":"project_1","sessionId":"sess_1","kind":"history_appended","agentId":"primary_1","runId":"run_1","data":{"entries":[{"offset":460,"kind":"run_summary","at":"2026-12-05T00:00:00.905Z","outcome":"completed","durationMs":805,"run":{"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":120,"outputTokens":12,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":0,"cacheCreationReports":0}},"total":{"runs":1,"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":120,"outputTokens":12,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":0,"cacheCreationReports":0}}}]}}
{"projectId":"project_1","sessionId":"sess_1","kind":"run_ended","agentId":"primary_1","runId":"run_1","data":{"startedAt":"2026-12-05T00:00:00.100Z","endedAt":"2026-12-05T00:00:00.905Z","durationMs":805,"state":"idle","outcome":"completed","run":{"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":120,"outputTokens":12,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":0,"cacheCreationReports":0}},"total":{"runs":1,"turns":1,"modelRequests":1,"toolCalls":0,"usage":{"inputTokens":120,"outputTokens":12,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"reportedRequests":1,"inputReports":1,"outputReports":1,"cacheReadReports":0,"cacheCreationReports":0}}}}
```

**2. 终态写盘失败时的未确认退出事件**：

```json
{"projectId":"project_1","sessionId":"sess_1","kind":"run_exited_uncommitted","agentId":"primary_1","runId":"run_2","data":{"state":"failed","error":{"code":"execution_storage_error"}}}
```
