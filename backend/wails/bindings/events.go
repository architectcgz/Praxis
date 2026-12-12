package bindings

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"praxis/core"
	"praxis/sdk"
)

// SessionEventName 是桌面端唯一静态注册的强类型业务事件通道名称。
const SessionEventName = "praxis:session_event"

func init() {
	application.RegisterEvent[SessionEventEnvelope]("praxis:session_event")
}

// HistoryAppendedEventData 是 history_appended 事件的展示载荷，携带扁平且含 offset 的可见条目。
type HistoryAppendedEventData struct {
	Entries []HistoryEntry `json:"entries"`
}

// SubagentStartedEventData 是 subagent_started 事件的展示载荷，初始历史已扁平投影并剥离 reasoning_state。
type SubagentStartedEventData struct {
	Name           string         `json:"name"`
	DefinitionID   string         `json:"definitionId"`
	CreatedAt      time.Time      `json:"createdAt"`
	ParentAgentID  string         `json:"parentAgentId"`
	ParentRunID    string         `json:"parentRunId"`
	CallID         string         `json:"callId"`
	InitialHistory []HistoryEntry `json:"initialHistory"`
}

// SessionEventPayloads 按 EventKind 完整声明全部 21 种业务事件载荷类型，
// 供 Wails 绑定生成器产出全部载荷 TypeScript 接口并由前端直接派生联合事件类型。
type SessionEventPayloads struct {
	SessionTitleChanged    core.SessionTitleChanged    `json:"session_title_changed"`
	SessionApprovalUpdated core.SessionApprovalUpdated `json:"session_approval_updated"`
	HistoryAppended        HistoryAppendedEventData    `json:"history_appended"`
	RunNotStarted          core.RunNotStarted          `json:"run_not_started"`
	RunStarted             core.RunStarted             `json:"run_started"`
	RunEnded               core.RunEnded               `json:"run_ended"`
	RunExitedUncommitted   core.RunExitedUncommitted   `json:"run_exited_uncommitted"`
	AgentStateChanged      core.AgentStateChanged      `json:"agent_state_changed"`
	SubagentStarted        SubagentStartedEventData    `json:"subagent_started"`
	SubagentReleased       core.SubagentReleased       `json:"subagent_released"`
	TurnStarted            core.TurnStarted            `json:"turn_started"`
	TurnEnded              core.TurnEnded              `json:"turn_ended"`
	ModelRequestStarted    core.ModelRequestStarted    `json:"model_request_started"`
	ModelRequestEnded      core.ModelRequestEnded      `json:"model_request_ended"`
	TextDelta              core.TextDelta              `json:"text_delta"`
	ThinkingDelta          core.ThinkingDelta          `json:"thinking_delta"`
	ToolCall               core.ToolCall               `json:"tool_call"`
	ToolStarted            core.ToolStarted            `json:"tool_started"`
	ToolApprovalRequired   core.ToolApprovalRequired   `json:"tool_approval_required"`
	ToolApprovalResolved   core.ToolApprovalResolved   `json:"tool_approval_resolved"`
	ToolResult             core.ToolResult             `json:"tool_result"`
}

// SessionEventData 封装单次已投影事件载荷，经 MarshalJSON 直接输出契约既定的扁平 data JSON 对象。
type SessionEventData struct {
	value any
}

// MarshalJSON 直接序列化当前事件载荷，不增加外层包装键。
func (d SessionEventData) MarshalJSON() ([]byte, error) {
	if d.value == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(d.value)
}

// SessionEventEnvelope 是静态注册通道 praxis:session_event 的强类型信封，必含两级身份坐标。
// Payloads 仅用于向 Wails 绑定生成器暴露 21 种载荷类型映射，运行期恒为 nil 且不写入线缆 JSON。
type SessionEventEnvelope struct {
	ProjectID string                `json:"projectId"`
	SessionID string                `json:"sessionId"`
	Kind      core.EventKind        `json:"kind"`
	AgentID   string                `json:"agentId,omitempty"`
	RunID     string                `json:"runId,omitempty"`
	TurnID    string                `json:"turnId,omitempty"`
	Data      SessionEventData      `json:"data"`
	Payloads  *SessionEventPayloads `json:"payloads,omitempty"`
}

// EventBridge 负责订阅 SDK 事件、过滤脱敏并投影到单一静态 Wails 事件通道。
type EventBridge struct {
	desktop *application.App
	app     *sdk.App

	stopped atomic.Bool
	mu      sync.Mutex
	unsub   func()
}

// NewEventBridge 构造事件桥；app 为 nil（启动失败场景）时 Start 与 Stop 均为安全空操作。
func NewEventBridge(desktop *application.App, app *sdk.App) *EventBridge {
	return &EventBridge{
		desktop: desktop,
		app:     app,
	}
}

// Start 向 SDK 登记事件订阅；重复调用或停止后调用安全幂等。
func (b *EventBridge) Start() {
	if b == nil || b.desktop == nil || b.app == nil || b.stopped.Load() {
		return
	}
	b.mu.Lock()
	if b.stopped.Load() || b.unsub != nil {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	unsub := b.app.Subscribe(b.handle)

	b.mu.Lock()
	if b.stopped.Load() || b.unsub != nil {
		b.mu.Unlock()
		unsub()
		return
	}
	b.unsub = unsub
	b.mu.Unlock()
}

// Stop 幂等退订 SDK 事件并阻断后续向桌面窗口发送事件。
func (b *EventBridge) Stop() {
	if b == nil {
		return
	}
	b.stopped.Store(true)
	b.mu.Lock()
	unsub := b.unsub
	b.unsub = nil
	b.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (b *EventBridge) handle(event core.Event) {
	if b.stopped.Load() {
		return
	}
	envelope, ok := projectEvent(event)
	if !ok {
		return
	}
	b.desktop.Event.Emit(SessionEventName, envelope)
}

func projectEvent(event core.Event) (SessionEventEnvelope, bool) {
	if event.Payload == nil {
		return SessionEventEnvelope{}, false
	}
	var data any
	switch payload := event.Payload.(type) {
	case core.SessionTitleChanged:
		data = payload

	case core.SessionApprovalUpdated:
		if payload.SessionMode != nil {
			payload.SessionMode = new(*payload.SessionMode)
		}
		data = payload

	case core.HistoryAppended:
		data = HistoryAppendedEventData{
			Entries: projectHistoryEntries(payload.Entries),
		}

	case core.RunNotStarted:
		payload.Error = sanitizeFailure(payload.Error)
		data = payload

	case core.RunStarted:
		data = payload

	case core.RunEnded:
		payload.Error = sanitizeFailurePtr(payload.Error)
		data = payload

	case core.RunExitedUncommitted:
		payload.Error = sanitizeFailure(payload.Error)
		data = payload

	case core.AgentStateChanged:
		data = payload

	case core.SubagentStarted:
		data = SubagentStartedEventData{
			Name:           payload.Name,
			DefinitionID:   payload.DefinitionID,
			CreatedAt:      payload.CreatedAt,
			ParentAgentID:  payload.ParentAgentID,
			ParentRunID:    payload.ParentRunID,
			CallID:         payload.CallID,
			InitialHistory: projectHistoryEntries(payload.InitialHistory),
		}

	case core.SubagentReleased:
		data = payload

	case core.TurnStarted:
		data = payload

	case core.TurnEnded:
		data = payload

	case core.ModelRequestStarted:
		data = payload

	case core.ModelRequestEnded:
		payload.Error = sanitizeFailurePtr(payload.Error)
		payload.Timing = cloneTiming(payload.Timing)
		payload.Usage = cloneUsage(payload.Usage)
		data = payload

	case core.TextDelta:
		data = payload

	case core.ThinkingDelta:
		data = payload

	case core.ToolCall:
		data = payload

	case core.ToolStarted:
		data = payload

	case core.ToolApprovalRequired:
		data = payload

	case core.ToolApprovalResolved:
		data = payload

	case core.ToolResult:
		payload.Error = sanitizeFailurePtr(payload.Error)
		payload.Timing = cloneTiming(payload.Timing)
		data = payload

	default:
		return SessionEventEnvelope{}, false
	}

	return SessionEventEnvelope{
		ProjectID: event.Source.ProjectID,
		SessionID: event.Source.SessionID,
		Kind:      event.Kind(),
		AgentID:   event.Source.AgentID,
		RunID:     event.Source.RunID,
		TurnID:    event.Source.TurnID,
		Data:      SessionEventData{value: data},
	}, true
}
