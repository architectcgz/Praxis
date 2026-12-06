package core

import "time"

// EventKind 标识后端向宿主与前端推送的全部 20 种业务事件类型。
type EventKind string

// 分组 A：会话元数据事件（2 种）。
const (
	EventSessionTitleChanged    EventKind = "session_title_changed"
	EventSessionApprovalUpdated EventKind = "session_approval_updated"
)

// 分组 B：已持久化历史交付事件（1 种）。
const (
	EventHistoryAppended EventKind = "history_appended"
)

// 分组 C：Run 生命周期与 Agent 状态事件（4 种）。
const (
	EventRunStarted           EventKind = "run_started"
	EventRunEnded             EventKind = "run_ended"
	EventRunExitedUncommitted EventKind = "run_exited_uncommitted"
	EventAgentStateChanged    EventKind = "agent_state_changed"
)

// 分组 D：子代理协作事件（2 种）。
const (
	EventSubagentStarted  EventKind = "subagent_started"
	EventSubagentReleased EventKind = "subagent_released"
)

// 分组 E：运行期流式活动与主代理审批事件（11 种）。
const (
	EventTurnStarted          EventKind = "turn_started"
	EventTurnEnded            EventKind = "turn_ended"
	EventModelRequestStarted  EventKind = "model_request_started"
	EventModelRequestEnded    EventKind = "model_request_ended"
	EventTextDelta            EventKind = "text_delta"
	EventThinkingDelta        EventKind = "thinking_delta"
	EventToolCall             EventKind = "tool_call"
	EventToolStarted          EventKind = "tool_started"
	EventToolApprovalRequired EventKind = "tool_approval_required"
	EventToolApprovalResolved EventKind = "tool_approval_resolved"
	EventToolResult           EventKind = "tool_result"
)

// TurnStatus 标识单轮 ReAct 回合的结束状态。
type TurnStatus string

const (
	TurnStatusCompleted   TurnStatus = "completed"
	TurnStatusFailed      TurnStatus = "failed"
	TurnStatusInterrupted TurnStatus = "interrupted"
)

// ModelRequestStatus 标识单次模型请求结束事件的状态。
type ModelRequestStatus string

const (
	ModelRequestStatusCompleted   ModelRequestStatus = "completed"
	ModelRequestStatusFailed      ModelRequestStatus = "failed"
	ModelRequestStatusInterrupted ModelRequestStatus = "interrupted"
)

// RiskVerdict 标识 auto 模式下风险审核模型给出的结构化判定结论。
type RiskVerdict string

const (
	RiskVerdictSafe      RiskVerdict = "safe"
	RiskVerdictDangerous RiskVerdict = "dangerous"
	RiskVerdictUncertain RiskVerdict = "uncertain"
)

// Valid 判断风险审核结论枚举是否合法。
func (v RiskVerdict) Valid() bool {
	return v == RiskVerdictSafe || v == RiskVerdictDangerous || v == RiskVerdictUncertain
}

// EventSource 标识业务事件的会话、Agent、Run 与 Turn 来源坐标；不适用的字段留空。
type EventSource struct {
	SessionID string `json:"sessionId,omitempty"`
	AgentID   string `json:"agentId,omitempty"`
	RunID     string `json:"runId,omitempty"`
	TurnID    string `json:"turnId,omitempty"`
}

// EventPayload 由本包封闭定义，全部 20 种业务事件载荷均实现该接口。
type EventPayload interface {
	eventKind() EventKind
}

// Event 是 Go 核心与 SDK 间投递的不可变业务事件。
type Event struct {
	Source  EventSource
	Payload EventPayload
}

// Kind 返回事件载荷对应的稳定事件类型标识；Payload 为 nil 时返回空字符串。
func (e Event) Kind() EventKind {
	if e.Payload == nil {
		return ""
	}
	return e.Payload.eventKind()
}

// EventEnvelope 是跨宿主传输层使用的统一事件 JSON 信封（SessionID 绑定在通道上下文中）。
// Data 由宿主投影层填入去 reasoning_state、保物理 offset 的线缆载荷，避免核心层直接序列化内存结构。
type EventEnvelope struct {
	Kind    EventKind `json:"kind"`
	AgentID string    `json:"agentId,omitempty"`
	RunID   string    `json:"runId,omitempty"`
	TurnID  string    `json:"turnId,omitempty"`
	Data    any       `json:"data"`
}

// SessionTitleChanged 通知会话自动命名或手动改名成功。
type SessionTitleChanged struct {
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (SessionTitleChanged) eventKind() EventKind { return EventSessionTitleChanged }

// SessionApprovalUpdated 通知会话级审批模式覆盖或继承状态变更。
type SessionApprovalUpdated struct {
	GlobalMode    ApprovalMode  `json:"globalMode"`
	SessionMode   *ApprovalMode `json:"sessionMode,omitempty"`
	EffectiveMode ApprovalMode  `json:"effectiveMode"`
}

func (SessionApprovalUpdated) eventKind() EventKind { return EventSessionApprovalUpdated }

// HistoryAppended 交付已写入 JSONL 并取得物理偏移的历史记录列表（不含 reasoning_state）。
type HistoryAppended struct {
	Entries []HistoryEntry `json:"entries"`
}

func (HistoryAppended) eventKind() EventKind { return EventHistoryAppended }

// RunStarted 通知目标 Agent 的新 Run 已准入并启动。
type RunStarted struct {
	StartedAt time.Time `json:"startedAt"`
}

func (RunStarted) eventKind() EventKind { return EventRunStarted }

// RunEnded 通知终态 run_summary 刷盘成功并携带本次与全历史累计统计。
type RunEnded struct {
	StartedAt  time.Time   `json:"startedAt"`
	EndedAt    time.Time   `json:"endedAt"`
	DurationMS int64       `json:"durationMs"`
	State      AgentState  `json:"state"`
	Outcome    RunOutcome  `json:"outcome"`
	Error      *Failure    `json:"error,omitempty"`
	Run        RunStats    `json:"run"`
	Total      AgentTotals `json:"total"`
}

func (RunEnded) eventKind() EventKind { return EventRunEnded }

// RunExitedUncommitted 通知终态 run_summary 写盘失败但执行槽已安全释放。
type RunExitedUncommitted struct {
	State AgentState `json:"state"`
	Error Failure    `json:"error"`
}

func (RunExitedUncommitted) eventKind() EventKind { return EventRunExitedUncommitted }

// AgentStateChanged 通知 Agent 在 executing 与 waiting 状态间切换。
type AgentStateChanged struct {
	State AgentState `json:"state"`
}

func (AgentStateChanged) eventKind() EventKind { return EventAgentStateChanged }

// SubagentStarted 通知新子代理已完成登记并携带初始委派历史。
type SubagentStarted struct {
	Name           string         `json:"name"`
	DefinitionID   string         `json:"definitionId"`
	CreatedAt      time.Time      `json:"createdAt"`
	ParentAgentID  string         `json:"parentAgentId"`
	ParentRunID    string         `json:"parentRunId"`
	CallID         string         `json:"callId"`
	InitialHistory []HistoryEntry `json:"initialHistory"`
}

func (SubagentStarted) eventKind() EventKind { return EventSubagentStarted }

// SubagentReleased 通知子代理已结束并从当次主 Run 活跃集合释放。
type SubagentReleased struct{}

func (SubagentReleased) eventKind() EventKind { return EventSubagentReleased }

// TurnStarted 通知新一轮 ReAct 回合开始。
type TurnStarted struct{}

func (TurnStarted) eventKind() EventKind { return EventTurnStarted }

// TurnEnded 通知当前 ReAct 回合结束并闭合对应的 TurnStarted。
type TurnEnded struct {
	Status TurnStatus `json:"status"`
}

func (TurnEnded) eventKind() EventKind { return EventTurnEnded }

// ModelRequestStarted 通知单次模型请求（迭代、摘要或风险审核）开始。
type ModelRequestStarted struct {
	RequestID  string            `json:"requestId"`
	Stage      ModelRequestStage `json:"stage"`
	RetryCount int               `json:"retryCount"`
	Model      ModelChoice       `json:"model"`
	StartedAt  time.Time         `json:"startedAt"`
}

func (ModelRequestStarted) eventKind() EventKind { return EventModelRequestStarted }

// ModelRequestEnded 通知单次模型请求结束并刷新运行期进度与失败原因。
type ModelRequestEnded struct {
	RequestID  string             `json:"requestId"`
	Stage      ModelRequestStage  `json:"stage"`
	Status     ModelRequestStatus `json:"status"`
	RetryCount int                `json:"retryCount"`
	Timing     *Timing            `json:"timing,omitempty"`
	Usage      *Usage             `json:"usage,omitempty"`
	Error      *Failure           `json:"error,omitempty"`
}

func (ModelRequestEnded) eventKind() EventKind { return EventModelRequestEnded }

// TextDelta 转发模型流式正文增量。
type TextDelta struct {
	Text string `json:"text"`
}

func (TextDelta) eventKind() EventKind { return EventTextDelta }

// ThinkingDelta 转发模型流式展示用思考增量。
type ThinkingDelta struct {
	Text string `json:"text"`
}

func (ThinkingDelta) eventKind() EventKind { return EventThinkingDelta }

// ToolCall 转发模型发起的完整工具调用声明。
type ToolCall struct {
	CallID string `json:"callId"`
	Name   string `json:"name"`
	Input  string `json:"input"`
}

func (ToolCall) eventKind() EventKind { return EventToolCall }

// ToolStarted 通知工具通过权限与审批门控正式开始执行。
type ToolStarted struct {
	CallID string `json:"callId"`
	Timing Timing `json:"timing"`
}

func (ToolStarted) eventKind() EventKind { return EventToolStarted }

// ToolApprovalRequired 仅由主代理触发，携带冻结参数原文与可选 AI 风险提示请求人工审批。
type ToolApprovalRequired struct {
	CallID       string       `json:"callId"`
	Name         string       `json:"name"`
	Input        string       `json:"input"`
	Action       ApprovalMode `json:"action"`
	RiskVerdict  RiskVerdict  `json:"riskVerdict,omitempty"`
	AIRiskReason string       `json:"aiRiskReason,omitempty"`
}

func (ToolApprovalRequired) eventKind() EventKind { return EventToolApprovalRequired }

// ToolApprovalResolved 通知对应待审批卡片已完成裁决或随取消失效。
type ToolApprovalResolved struct {
	CallID string `json:"callId"`
}

func (ToolApprovalResolved) eventKind() EventKind { return EventToolApprovalResolved }

// ToolResult 实时推送单个工具执行完毕后的结构化回执。
type ToolResult struct {
	CallID string   `json:"callId"`
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Error  *Failure `json:"error,omitempty"`
	Timing *Timing  `json:"timing,omitempty"`
}

func (ToolResult) eventKind() EventKind { return EventToolResult }
