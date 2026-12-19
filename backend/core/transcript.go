package core

import (
	"encoding/json"
	"errors"
	"time"
)

// TranscriptVersion 标识当前可分析 JSONL 转录格式版本号。
const TranscriptVersion = 2

// MessageRole 表示对话消息记录的发言角色。
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleTool      MessageRole = "tool"
)

// Valid 判断消息角色是否合法。
func (r MessageRole) Valid() bool {
	switch r {
	case RoleUser, RoleAssistant, RoleTool:
		return true
	default:
		return false
	}
}

// BlockKind 表示消息内容块的结构化类型。
type BlockKind string

const (
	BlockText       BlockKind = "text"
	BlockThinking   BlockKind = "thinking"
	BlockToolCall   BlockKind = "tool_call"
	BlockToolResult BlockKind = "tool_result"
	BlockImage      BlockKind = "image"
	BlockAttachment BlockKind = "attachment"
)

// Valid 判断内容块类型是否合法。
func (k BlockKind) Valid() bool {
	switch k {
	case BlockText, BlockThinking, BlockToolCall, BlockToolResult, BlockImage, BlockAttachment:
		return true
	default:
		return false
	}
}

// 模型停止原因、运行终态与消息来源的统一领域常量。
const (
	StopEndTurn   = "end_turn"
	StopToolCalls = "tool_calls"
	StopMaxTokens = "max_tokens"
	StopSequence  = "stop_sequence"

	OutcomeCompleted   = "completed"
	OutcomeInterrupted = "interrupted"
	OutcomeFailed      = "failed"

	OriginUser       = "user"
	OriginProactive  = "proactive"
	OriginJobSummary = "job_summary"
	OriginHandoff    = "handoff"
)

// ContentBlock 表示单条消息中的结构化内容块（文本、思考、工具调用/回执及多模态槽位）。
type ContentBlock struct {
	Kind           BlockKind       `json:"kind"`
	Text           string          `json:"text,omitempty"`
	ToolCallID     string          `json:"toolCallId,omitempty"`
	ToolName       string          `json:"toolName,omitempty"`
	ToolInput      json.RawMessage `json:"toolInput,omitempty"`
	ToolOK         bool            `json:"toolOk,omitempty"`
	ToolError      string          `json:"toolError,omitempty"`
	ToolDurationMS int64           `json:"toolDurationMs,omitempty"`
	SpilledPath    string          `json:"spilledPath,omitempty"`
	MimeType       string          `json:"mimeType,omitempty"`
	URL            string          `json:"url,omitempty"`
	FileName       string          `json:"fileName,omitempty"`
}

// TextBlock 构造纯文本内容块。
func TextBlock(text string) ContentBlock {
	return ContentBlock{
		Kind: BlockText,
		Text: text,
	}
}

// ThinkingBlock 构造模型思考内容块。
func ThinkingBlock(text string) ContentBlock {
	return ContentBlock{
		Kind: BlockThinking,
		Text: text,
	}
}

// ToolCallBlock 构造工具调用内容块。
func ToolCallBlock(callID, toolName string, input json.RawMessage) ContentBlock {
	return ContentBlock{
		Kind:       BlockToolCall,
		ToolCallID: callID,
		ToolName:   toolName,
		ToolInput:  input,
	}
}

// ToolResultBlock 构造工具执行回执内容块。
func ToolResultBlock(
	callID string,
	toolName string,
	text string,
	ok bool,
	errText string,
	durationMS int64,
	spilledPath string,
) ContentBlock {
	return ContentBlock{
		Kind:           BlockToolResult,
		ToolCallID:     callID,
		ToolName:       toolName,
		Text:           text,
		ToolOK:         ok,
		ToolError:      errText,
		ToolDurationMS: durationMS,
		SpilledPath:    spilledPath,
	}
}

// ReasoningState 保存协议级推理续传不透明载荷，仅在同源服务商、协议与模型间原样回传。
type ReasoningState struct {
	ProviderID string          `json:"providerId"`
	Protocol   Protocol        `json:"protocol"`
	ModelID    string          `json:"modelId"`
	Payload    json.RawMessage `json:"payload"`
}

// Validate 校验推理续传状态的来源标识、受支持协议与限长合法 JSON 载荷。
func (s ReasoningState) Validate() error {
	if s.ProviderID == "" {
		return NewError(
			ErrInvalidInput,
			"推理状态缺少服务商标识。",
			errors.New("reasoning state providerId is required"),
		)
	}
	if !s.Protocol.Valid() {
		return NewError(
			ErrInvalidInput,
			"推理状态协议不受支持。",
			errors.New("reasoning state protocol is invalid"),
		)
	}
	if s.ModelID == "" {
		return NewError(
			ErrInvalidInput,
			"推理状态缺少模型标识。",
			errors.New("reasoning state modelId is required"),
		)
	}
	if len(s.Payload) == 0 || len(s.Payload) > MaxReasoningStateBytes || !json.Valid(s.Payload) {
		return NewError(
			ErrInvalidInput,
			"推理状态载荷格式非法或超出大小限制。",
			errors.New("reasoning state payload must be valid non-empty json within size limit"),
		)
	}
	return nil
}

// RecordKind 表示 JSONL 转录文件的 5 类顶层记录类型。
type RecordKind string

const (
	RecordMeta    RecordKind = "meta"
	RecordMessage RecordKind = "msg"
	RecordCompact RecordKind = "compact"
	RecordTrace   RecordKind = "trace"
	RecordRunEnd  RecordKind = "run_end"
)

// Valid 判断转录记录类型是否合法。
func (k RecordKind) Valid() bool {
	switch k {
	case RecordMeta, RecordMessage, RecordCompact, RecordTrace, RecordRunEnd:
		return true
	default:
		return false
	}
}

// TranscriptRecord 是面向 jq 分析与 LLM 上下文重放的统一单行 JSONL 记录模型。
type TranscriptRecord struct {
	Seq            int64           `json:"seq"`
	Kind           RecordKind      `json:"kind"`
	Version        int             `json:"v,omitempty"`
	At             time.Time       `json:"at"`
	RoomID         string          `json:"room,omitempty"`
	RoomKind       RoomKind        `json:"roomKind,omitempty"`
	Segment        int             `json:"segment,omitempty"`
	WorkDir        string          `json:"workDir,omitempty"`
	ScheduleID     string          `json:"scheduleId,omitempty"`
	ScheduleName   string          `json:"scheduleName,omitempty"`
	RunID          string          `json:"runId,omitempty"`
	Turn           int             `json:"turn,omitempty"`
	Role           MessageRole     `json:"role,omitempty"`
	AgentID        string          `json:"agentId,omitempty"`
	Speaker        string          `json:"speaker,omitempty"`
	Origin         string          `json:"origin,omitempty"`
	Mentions       []string        `json:"mentions,omitempty"`
	Model          string          `json:"model,omitempty"`
	ReasoningLevel string          `json:"reasoningLevel,omitempty"`
	StopReason     string          `json:"stopReason,omitempty"`
	LatencyMS      int64           `json:"latencyMs,omitempty"`
	TTFTMS         int64           `json:"ttftMs,omitempty"`
	Tokens         *Usage          `json:"tokens,omitempty"`
	Skills         []string        `json:"skills,omitempty"`
	Blocks         []ContentBlock  `json:"blocks,omitempty"`
	ReasoningState *ReasoningState `json:"reasoningState,omitempty"`

	Trigger             string  `json:"trigger,omitempty"`
	CompactedThroughSeq int64   `json:"compactedThroughSeq,omitempty"`
	RetainedSeqs        []int64 `json:"retainedSeqs,omitempty"`
	BeforeTokens        int     `json:"beforeTokens,omitempty"`
	AfterTokens         int     `json:"afterTokens,omitempty"`
	FlushedMemory       bool    `json:"flushedMemory,omitempty"`
	Summary             string  `json:"summary,omitempty"`

	TraceEvent string         `json:"event,omitempty"`
	TraceData  map[string]any `json:"data,omitempty"`

	Outcome   string `json:"outcome,omitempty"`
	Turns     int    `json:"turns,omitempty"`
	ToolCalls int    `json:"toolCalls,omitempty"`
	ErrText   string `json:"err,omitempty"`
}
