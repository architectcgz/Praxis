---
id: contract-events
layer: contract
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-EXEC-03, REQ-TOOL-03, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol]
read_when: 任意生产、转换或消费底层模型 SSE 流事件，或引擎向守护层与消息渠道推送的 6 种核心 StreamEvent 时必读。
---

# 事件协议契约（`events`）

本契约定义 Praxis 内外两层精简事件协议：
1. **底层协议流事件（`provider.ProviderEvent`）**：三大模型协议（`openai_chat` / `openai_responses` / `anthropic`）解码后的内部 SSE 事件，仅在 `provider -> modelcall` 之间流转；
2. **核心运行流事件（`core.StreamEvent`）**：由 `engine` 在运行期向 `daemon` 与通道投影发射的 **6 种统一业务事件**，自带 `RoomID`、`RunID`、`AgentID` 与 `Turn` 坐标，天然支持私聊流式与群聊多 Agent 发言路由。

---

## 1. 适用边界与不变量

- **生产方**：`provider` 生产 `ProviderEvent`；`engine`（`Room` / `RunLoop` / `FloorController`）生产 `core.StreamEvent`。
- **消费方**：`modelcall` 消费 `ProviderEvent` 并保序组装完整响应；`daemon` 消费 `core.StreamEvent` 并驱动 `channel`（C2C 流式节流器、群聊分 Agent 发送、审批提示与终态收尾）。
- **核心不变量**：
  1. **每条核心事件自带 Agent 身份**：所有 `core.StreamEvent` 必填 `RoomID`、`RunID`、`AgentID`，确保多 Agent 群聊房间里通道层可精确按 `AgentID` 匹配对应 QQ 机器人头像或角色署名。
  2. **敏感信息零泄漏**：事件严禁携带 `SystemPrompt`、API Key、`reasoningState` 密文或原始 `Cause.Error()`；失败信息统一使用遵循 `contract-error-protocol` 的脱敏 `*core.AppError` / `ErrorSummary`。
  3. **背压与排空闭合**：`provider.Stream` 使用有界缓冲通道（默认 16）与单帧/总响应上限（8 MiB）及读空闲超时；`complete` 与 `error` 互斥且至多发送一次，之后关闭通道；调用方提前中止必须取消 `ctx` 并排空通道直至关闭。
  4. **单次 Run 唯一终态**：每个 `RunID` 启动后有且仅有一次 `EventRunFinished` 收尾（`completed` | `interrupted` | `failed`），确保通道流式状态必然闭合，不永久悬停。
  5. **审批提示顺序屏障**：`daemon` 收到 `EventApprovalNeeded` 并将审批提示**成功发送至聊天渠道后**，才向 `approval.Gate` 标记提示已送达屏障，防止用户此前预发的消息被误判为审批响应。

---

## 2. 第一层：内部模型协议流事件（`provider.ProviderEvent`）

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
	EventTextDelta      StreamEventKind = "text_delta"
	EventThinkingDelta  StreamEventKind = "thinking_delta"
	EventToolProgress   StreamEventKind = "tool_progress"
	EventApprovalNeeded StreamEventKind = "approval_needed"
	EventFloorChanged   StreamEventKind = "floor_changed"
	EventRunFinished    StreamEventKind = "run_finished"
)

type StreamEvent struct {
	Kind     StreamEventKind
	RoomID   string
	RunID    string
	AgentID  string
	Turn     int
	Text     string            // EventTextDelta / EventThinkingDelta / EventRunFinished(FinalText)
	Tool     *ToolProgress     // EventToolProgress
	Approval *ApprovalPrompt   // EventApprovalNeeded
	Floor    *FloorTransition  // EventFloorChanged
	Summary  *RunFinishSummary // EventRunFinished
}
```

### 3.2 6 种变体语义表

| 变体 `Kind` | 载荷结构 | 触发时机与消费行为 |
| --- | --- | --- |
| `text_delta` | `Text: string` | 助手正文增量到达。C2C 模式喂给流式节流器实时刷新；群聊模式在通道侧按回合累积并在回合结束时作为完整消息发送。 |
| `thinking_delta` | `Text: string` | 思考过程增量到达。本地控制台可按需展示，QQ 等外部聊天默认静默不刷屏；不回传模型。 |
| `tool_progress` | `ToolProgress{Phase, CallID, ToolName, Summary, OK, DurationMs}` | `Phase` 为 `"declared"`（模型声明调用）、`"started"`（通过审批开始执行）或 `"finished"`（单工具执行完毕）。用于向用户展示简洁工具状态（如“正在读取文件…”）。 |
| `approval_needed` | `ApprovalPrompt{ApprovalID, CallID, ToolName, Preview, RiskNote, TimeoutSec}` | 高危工具进入人工等待态。`ApprovalID` 为 2-4 位短码，`Preview` 为冻结命令/修改全文，`RiskNote` 为可选 AI 风险提示。渠道立即向主人推送并提示显式 `/y` / `/n`（群聊提示 `@我 /y`）。 |
| `floor_changed` | `FloorTransition{FromAgent, ToAgent, Reason, Hop}` | 群聊多 Agent 房间发生发言权切换（如 `mention_queue`、`handoff`、`freeform`）时触发。供日志追踪、控制台提示与通道切换发送机器人。 |
| `run_finished` | `RunFinishSummary{Outcome, FinalText, Turns, ToolCalls, DurationMs, Usage, Err}` | 单次 Agent Run 终态落盘后发射（`Outcome`: `"completed"` / `"interrupted"` / `"failed"`）。闭合 C2C 流式气泡、发送群聊最终文本（若未发）或输出脱敏 `Err.UserMessage`。 |

---

## 4. 最小合法样例

**私聊单轮带工具审批与完成的事件序列**：

```json
{"kind":"tool_progress","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"tool":{"phase":"declared","callId":"call_1","toolName":"shell","summary":"go build ./..."}}
{"kind":"approval_needed","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"approval":{"approvalId":"a3","callId":"call_1","toolName":"shell","preview":"workdir: /repo\nscript: go build ./...","timeoutSec":300}}
{"kind":"tool_progress","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":1,"tool":{"phase":"finished","callId":"call_1","toolName":"shell","ok":true,"durationMs":842}}
{"kind":"text_delta","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":2,"text":"构建已通过，没有报错。"}
{"kind":"run_finished","roomId":"c2c-main","runId":"run_01j","agentId":"primary","turn":2,"summary":{"outcome":"completed","finalText":"构建已通过，没有报错。","turns":2,"toolCalls":1,"durationMs":3420,"usage":{"in":1240,"out":38,"cacheRead":960}}}
```

**群聊房间发言权交接事件**：

```json
{"kind":"floor_changed","roomId":"room_dev","runId":"run_01k","agentId":"coder","turn":0,"floor":{"fromAgent":"architect","toAgent":"coder","reason":"handoff","hop":2}}
```
