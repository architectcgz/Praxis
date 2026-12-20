---
id: contract-events
layer: contract
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-TOOL-03, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol]
read_when: 生产或消费底层模型流事件（provider -> modelcall）与核心运行流事件（engine -> daemon/channel）时必读。
---

# 双层运行事件契约（`events`）

系统严格区分两层事件模型，绝不混用：
1. **内部模型协议流事件（`provider.StreamEvent`）**：仅供 `provider -> modelcall` 传输，封装底层模型流碎片与同源协议推理续传状态（`ReasoningState`）。
2. **核心运行流事件（`core.StreamEvent`）**：由 `engine` 在运行期向 `daemon` 与通道投影发射的 **6 种统一业务事件**，自带 `RoomID`、`RunID`、`AgentID`、`Speaker` 与 `Turn` 坐标，统一驱动私聊与群聊流式回复、工具进展、审批提示与终态收尾。

---

## 1. 适用边界与不变量

- **生产方**：`provider` 生产内部模型流事件；`engine`（`Room` / `RunLoop`）生产 `core.StreamEvent`。
- **消费方**：`modelcall` 消费协议流事件并保序组装完整响应；`daemon` 消费 `core.StreamEvent` 并驱动 `channel`（Telegram 私聊/群聊 `ThrottledStream`、QQ C2C `ThrottledStream` 或群完整发送、审批提示与终态收尾）。
- **核心不变量**：
  1. **每条核心事件自带房间与 Agent 坐标**：所有 `core.StreamEvent` 必填 `RoomID`、`RunID`、`AgentID`，确保多房间并发运行期间流式状态与审批提示精准路由。
  2. **敏感信息零泄漏**：事件严禁携带 `SystemPrompt`、API Key、`reasoningState` 密文或原始 `Cause.Error()`；失败信息统一使用遵循 `contract-error-protocol` 的脱敏 `ErrText`。
  3. **背压与排空闭合**：`provider.Stream` 使用有界缓冲通道与单帧/总响应上限（8 MiB）及读空闲超时；`complete` 与 `error` 互斥且至多发送一次，之后关闭通道；调用方提前中止必须取消 `ctx` 并排空通道直至关闭。
  4. **单次 Run 唯一终态**：每个 `RunID` 启动后有且仅有一次 `EventRunFinished` 收尾（`completed` | `interrupted` | `failed`），确保通道流式状态必然闭合，不永久悬停。
  5. **审批提示顺序屏障**：`daemon` 收到 `EventApprovalRequired` 并将审批提示**成功发送至聊天渠道后**，才向 `approval.Gate` 标记提示已送达屏障，防止用户此前预发的消息被误判为审批响应。

---

## 2. 第一层：内部模型协议流事件（`provider`）

仅供 `provider -> modelcall` 内部使用：

| `Kind` | 有效字段 | 说明 |
| --- | --- | --- |
| `text_delta` | `Text`, `OutputIndex?` | 助手正文文本增量 |
| `thinking_delta` | `Text`, `OutputIndex?` | 思考/推理展示增量（含 Anthropic thinking 与 OpenAI-compatible `reasoning_content`） |
| `reasoning_state` | `ReasoningState`, `OutputIndex?` | 协议级推理续传载荷（在解码边界绑定 `provider/protocol/model`；绝不透传至 `core.StreamEvent`） |
| `tool_call` | `ToolCall{ID, Name, Arguments}`, `OutputIndex?` | 完整工具调用声明（流式参数拼接统一使用 `strings.Builder`） |
| `usage` | `core.Usage` | 上游单次请求上报用量（指针字段区分 `nil` 未知与 `&0` 真实零值） |
| `complete` | `StopReason` | 协议流正常闭合（含容错归一化：带工具调用却标 `stop` 时归一为 `tool_calls`） |
| `error` | `Err`（已归一为 `*core.AppError`） | 协议流异常中断或契约违背（空块响应归为 `ErrUpstream(contract_violation)`） |

---

## 3. 第二层：核心运行流事件（6 变体 `core.StreamEvent`）

### 3.1 统一结构（`backend/core`）

```go
type StreamEventKind string

const (
	EventTurnStarted      StreamEventKind = "turn_started"
	EventTextDelta        StreamEventKind = "text_delta"
	EventThinkingDelta    StreamEventKind = "thinking_delta"
	EventToolState        StreamEventKind = "tool_state"
	EventApprovalRequired StreamEventKind = "approval_required"
	EventRunFinished      StreamEventKind = "run_finished"
)

type StreamEvent struct {
	Kind     StreamEventKind  `json:"kind"`
	RoomID   string           `json:"roomId"`
	RunID    string           `json:"runId"`
	AgentID  string           `json:"agentId"`
	Speaker  string           `json:"speaker,omitempty"`
	Turn     int              `json:"turn,omitempty"`
	Text     string           `json:"text,omitempty"`
	CallID   string           `json:"callId,omitempty"`
	ToolName string           `json:"toolName,omitempty"`
	ToolStep string           `json:"toolStep,omitempty"`
	ToolOK   bool             `json:"toolOk,omitempty"`
	Approval *PendingApproval `json:"approval,omitempty"`
	Outcome  string           `json:"outcome,omitempty"`
	ErrText  string           `json:"err,omitempty"`
	At       time.Time        `json:"at"`
}
```

### 3.2 6 种变体语义表

| 变体 `Kind` | 有效字段 | 触发时机与消费行为 |
| --- | --- | --- |
| `turn_started` | `Turn` | 单次 ReAct 迭代轮次启动时发射，用于重置当轮流式文本累积或通知终端新回合开始。 |
| `text_delta` | `Text` | 助手正文增量到达。Telegram 私聊与群聊以及 QQ 私聊喂给 `ThrottledStream` 实时原地刷新；不支持流式的目标按回合累积并在结束时发送。群聊 `[PASS]` 前缀由引擎流过滤器抑制，确认静默时不向外发射。 |
| `thinking_delta` | `Text` | 思考过程增量到达。本地控制台可按需展示，Telegram/QQ 外部聊天默认静默不刷屏；不回传模型。 |
| `tool_state` | `CallID`, `ToolName`, `ToolStep`, `ToolOK`, `Text` | 工具阶段推进（如 `"declared"` / `"started"` / `"finished"`），向用户展示简洁工具进展。 |
| `approval_required` | `Approval *PendingApproval` | 高危工具进入人工等待态。`PendingApproval` 携带短码、工具名、冻结参数预览与超时秒数；渠道立即向主人推送并提示显式 `/y` / `/n`（仅接受主人本人裁决）。 |
| `run_finished` | `Outcome`, `Text`, `ErrText` | 单次 Run 终态落盘后发射（`Outcome`: `"completed"` / `"interrupted"` / `"failed"`）。闭合流式气泡、发送未流出的最终文本（`[PASS]` 静默除外）或输出脱敏 `ErrText`。 |

---

## 4. 最小合法样例

**带工具审批与流式完成的事件序列**：

```json
{"kind":"turn_started","roomId":"c2c-main","runId":"run_01j","agentId":"primary","speaker":"Praxis","turn":1,"at":"2026-12-20T01:00:00.000Z"}
{"kind":"tool_state","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"callId":"call_1","toolName":"shell","toolStep":"declared","text":"go build ./...","at":"2026-12-20T01:00:00.200Z"}
{"kind":"approval_required","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"approval":{"shortId":"a3","callId":"call_1","toolName":"shell","preview":"workdir: /repo\nscript: go build ./..."},"at":"2026-12-20T01:00:00.250Z"}
{"kind":"tool_state","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"callId":"call_1","toolName":"shell","toolStep":"finished","toolOk":true,"at":"2026-12-20T01:00:02.100Z"}
{"kind":"turn_started","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":2,"at":"2026-12-20T01:00:02.120Z"}
{"kind":"text_delta","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":2,"text":"构建已通过，没有报错。","at":"2026-12-20T01:00:02.800Z"}
{"kind":"run_finished","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":2,"outcome":"completed","text":"构建已通过，没有报错。","at":"2026-12-20T01:00:02.850Z"}
```
