package core

import "time"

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
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId,omitempty"`
	RunID     string `json:"runId,omitempty"`
	TurnID    string `json:"turnId,omitempty"`
}

// EventPayload 表示业务事件载荷，具体取值由本包事件结构体定义。
type EventPayload any

// Event 是运行期向调用方回调投递的不可变业务事件。
type Event struct {
	Source  EventSource
	Payload EventPayload
}

// TurnStarted 通知新一轮 ReAct 回合开始。
type TurnStarted struct{}

// ModelRequestStarted 通知单次模型请求（迭代、摘要或风险审核）开始。
type ModelRequestStarted struct {
	RequestID  string            `json:"requestId"`
	Stage      ModelRequestStage `json:"stage"`
	RetryCount int               `json:"retryCount"`
	Model      ModelChoice       `json:"model"`
	StartedAt  time.Time         `json:"startedAt"`
}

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

// TextDelta 转发模型流式正文增量。
type TextDelta struct {
	Text string `json:"text"`
}

// ToolCall 转发模型发起的完整工具调用声明。
type ToolCall struct {
	CallID string `json:"callId"`
	Name   string `json:"name"`
	Input  string `json:"input"`
}

// ToolStarted 通知工具通过权限与审批门控正式开始执行。
type ToolStarted struct {
	CallID string `json:"callId"`
	Timing Timing `json:"timing"`
}

// ToolApprovalRequired 仅由主代理触发，携带冻结参数原文与可选 AI 风险提示请求人工审批。
type ToolApprovalRequired struct {
	CallID       string       `json:"callId"`
	Name         string       `json:"name"`
	Input        string       `json:"input"`
	Action       ApprovalMode `json:"action"`
	RiskVerdict  RiskVerdict  `json:"riskVerdict,omitempty"`
	AIRiskReason string       `json:"aiRiskReason,omitempty"`
}

// ToolResult 实时推送单个工具执行完毕后的结构化回执。
type ToolResult struct {
	CallID string   `json:"callId"`
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Error  *Failure `json:"error,omitempty"`
	Timing *Timing  `json:"timing,omitempty"`
}
