package core

import "time"

// StreamEventKind 标识房间运行期间向外广播的 6 类实时流式事件。
type StreamEventKind string

const (
	EventTurnStarted      StreamEventKind = "turn_started"
	EventTextDelta        StreamEventKind = "text_delta"
	EventThinkingDelta    StreamEventKind = "thinking_delta"
	EventToolState        StreamEventKind = "tool_state"
	EventApprovalRequired StreamEventKind = "approval_required"
	EventRunFinished      StreamEventKind = "run_finished"
)

// StreamEvent 承载房间流式输出、工具进展、审批请求与运行终态，携带归属房间与发言智能体标识。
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
