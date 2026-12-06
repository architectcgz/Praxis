package core

import (
	"errors"
	"time"
)

const (
	// HistoryVersion 是当前支持的 JSONL 历史文件格式版本号。
	HistoryVersion = 1
	// HistoryHeaderKind 是历史文件第 1 行静态身份头的固定类型标识。
	HistoryHeaderKind = "agent_meta"
)

// HistoryHeader 是 JSONL 文件第 1 行（offset == 0）的静态身份头，不混入历史分页列表。
type HistoryHeader struct {
	Kind          string    `json:"kind"`
	Version       int       `json:"version"`
	At            time.Time `json:"at"`
	Role          AgentRole `json:"role"`
	Name          string    `json:"name"`
	DefinitionID  string    `json:"definitionId"`
	ParentAgentID string    `json:"parentAgentId,omitempty"`
}

// NewHistoryHeader 构造当前版本号的 Agent 静态身份文件头。
func NewHistoryHeader(
	role AgentRole,
	name string,
	definitionID string,
	parentAgentID string,
	at time.Time,
) HistoryHeader {
	return HistoryHeader{
		Kind:          HistoryHeaderKind,
		Version:       HistoryVersion,
		At:            at.UTC(),
		Role:          role,
		Name:          name,
		DefinitionID:  definitionID,
		ParentAgentID: parentAgentID,
	}
}

// Validate 检查历史文件头的最小格式完整性与版本兼容性。
func (h HistoryHeader) Validate() error {
	if h.Kind != HistoryHeaderKind {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "header.kind", ErrParamReason: "invalid"},
			errors.New("history header kind must be agent_meta"),
		)
	}
	if h.Version != HistoryVersion {
		return NewError(
			ErrStorageIncompatibleVersion,
			map[string]any{ErrParamVersion: h.Version},
			errors.New("history header version is not supported"),
		)
	}
	if h.At.IsZero() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "header.at", ErrParamReason: "invalid"},
			errors.New("history header timestamp is required"),
		)
	}
	if h.Role == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "header.role", ErrParamReason: "invalid"},
			errors.New("history header role is required"),
		)
	}
	if h.Name == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "header.name", ErrParamReason: "invalid"},
			errors.New("history header name is required"),
		)
	}
	if h.DefinitionID == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "header.definitionId", ErrParamReason: "invalid"},
			errors.New("history header definitionId is required"),
		)
	}
	return nil
}

// HistoryKind 标识 5 类业务历史记录（不含文件头 agent_meta）。
type HistoryKind string

const (
	HistoryKindMessage     HistoryKind = "message"
	HistoryKindSummary     HistoryKind = "summary"
	HistoryKindError       HistoryKind = "error"
	HistoryKindInterrupted HistoryKind = "interrupted"
	HistoryKindRunSummary  HistoryKind = "run_summary"
)

// MessageRole 标识模型对话与工具交互中的消息角色。
type MessageRole string

const (
	MessageRoleUser      MessageRole = "user"
	MessageRoleAssistant MessageRole = "assistant"
	MessageRoleTool      MessageRole = "tool"
)

// Valid 判断消息角色枚举是否合法。
func (r MessageRole) Valid() bool {
	return r == MessageRoleUser || r == MessageRoleAssistant || r == MessageRoleTool
}

// MessageOrigin 区分普通用户输入与主代理下发给子代理的初始委派指令。
type MessageOrigin string

const (
	MessageOriginUser      MessageOrigin = ""
	MessageOriginDirective MessageOrigin = "directive"
)

// StopReason 标识跨模型协议归一后的 8 种响应停止原因。
type StopReason string

const (
	StopReasonCompleted    StopReason = "completed"
	StopReasonToolCalls    StopReason = "tool_calls"
	StopReasonTruncated    StopReason = "truncated"
	StopReasonFiltered     StopReason = "filtered"
	StopReasonPaused       StopReason = "paused"
	StopReasonRefused      StopReason = "refused"
	StopReasonStopSequence StopReason = "stop_sequence"
	StopReasonUnknown      StopReason = "unknown"
)

// ModelRequestStage 标识触发单次模型请求的业务阶段。
type ModelRequestStage string

const (
	ModelStageIteration  ModelRequestStage = "iteration"
	ModelStageSummary    ModelRequestStage = "summary"
	ModelStageRiskReview ModelRequestStage = "risk_review"
)

// RunOutcome 标识单次 Run 结算的终态结果。
type RunOutcome string

const (
	RunOutcomeCompleted   RunOutcome = "completed"
	RunOutcomeFailed      RunOutcome = "failed"
	RunOutcomeInterrupted RunOutcome = "interrupted"
)

// Valid 判断执行终态结果枚举是否合法。
func (o RunOutcome) Valid() bool {
	return o == RunOutcomeCompleted || o == RunOutcomeFailed || o == RunOutcomeInterrupted
}

// Failure 是对外接口、事件、JSONL 历史与工具回执共享的结构化失败值。
type Failure struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// UsageTotals 累计模型请求的已知 token 计数与各分项上报次数，以区分未知与零值。
type UsageTotals struct {
	InputTokens              int64  `json:"inputTokens"`
	OutputTokens             int64  `json:"outputTokens"`
	CacheReadInputTokens     int64  `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64  `json:"cacheCreationInputTokens"`
	ReportedRequests         uint64 `json:"reportedRequests"`
	InputReports             uint64 `json:"inputReports"`
	OutputReports            uint64 `json:"outputReports"`
	CacheReadReports         uint64 `json:"cacheReadReports"`
	CacheCreationReports     uint64 `json:"cacheCreationReports"`
}

// Add 仅在对应 token 分项非 nil 时累加数值并递增对应上报计数。
func (u *UsageTotals) Add(value Usage) {
	if !value.Reported() {
		return
	}
	u.ReportedRequests++
	if value.InputTokens != nil {
		u.InputTokens += *value.InputTokens
		u.InputReports++
	}
	if value.OutputTokens != nil {
		u.OutputTokens += *value.OutputTokens
		u.OutputReports++
	}
	if value.CacheReadInputTokens != nil {
		u.CacheReadInputTokens += *value.CacheReadInputTokens
		u.CacheReadReports++
	}
	if value.CacheCreationInputTokens != nil {
		u.CacheCreationInputTokens += *value.CacheCreationInputTokens
		u.CacheCreationReports++
	}
}

// AddTotals 将另一份用量汇总累加至当前汇总。
func (u *UsageTotals) AddTotals(other UsageTotals) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadInputTokens += other.CacheReadInputTokens
	u.CacheCreationInputTokens += other.CacheCreationInputTokens
	u.ReportedRequests += other.ReportedRequests
	u.InputReports += other.InputReports
	u.OutputReports += other.OutputReports
	u.CacheReadReports += other.CacheReadReports
	u.CacheCreationReports += other.CacheCreationReports
}

// RunStats 记录单次 Run 的迭代轮数、模型请求总数、工具步数与汇总用量。
type RunStats struct {
	Turns         uint64      `json:"turns"`
	ModelRequests uint64      `json:"modelRequests"`
	ToolCalls     uint64      `json:"toolCalls"`
	Usage         UsageTotals `json:"usage"`
}

// Add 将另一份单次统计增量累加至当前 RunStats。
func (s *RunStats) Add(other RunStats) {
	s.Turns += other.Turns
	s.ModelRequests += other.ModelRequests
	s.ToolCalls += other.ToolCalls
	s.Usage.AddTotals(other.Usage)
}

// AgentTotals 记录截至某次 Run 结束该 Agent 的全历史累计前缀和。
type AgentTotals struct {
	Runs          uint64      `json:"runs"`
	Turns         uint64      `json:"turns"`
	ModelRequests uint64      `json:"modelRequests"`
	ToolCalls     uint64      `json:"toolCalls"`
	Usage         UsageTotals `json:"usage"`
}

// AddRun 将一次已结算 Run 的统计累加进 Agent 全历史前缀和。
func (t *AgentTotals) AddRun(stats RunStats) {
	t.Runs++
	t.Turns += stats.Turns
	t.ModelRequests += stats.ModelRequests
	t.ToolCalls += stats.ToolCalls
	t.Usage.AddTotals(stats.Usage)
}

// Message 记录对话与工具交互事实，是唯一参与模型重放的正文条目载荷。
type Message struct {
	Role       MessageRole    `json:"role"`
	Origin     MessageOrigin  `json:"origin,omitempty"`
	Content    []ContentBlock `json:"content"`
	Model      *ModelChoice   `json:"model,omitempty"`
	StopReason StopReason     `json:"stopReason,omitempty"`
	Timing     *Timing        `json:"timing,omitempty"`
	Usage      *Usage         `json:"usage,omitempty"`
}

// Validate 检查对话消息载荷的最小格式完整性。
func (m Message) Validate() error {
	if !m.Role.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "message.role", ErrParamReason: "invalid"},
			errors.New("message role is invalid"),
		)
	}
	if len(m.Content) == 0 {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "message.content", ErrParamReason: "empty"},
			errors.New("message content must contain at least one block"),
		)
	}
	for _, block := range m.Content {
		if err := block.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Summary 记录上下文压缩检查点，同时保留原样续接的历史偏移与已加载延迟工具清单。
type Summary struct {
	Text            string       `json:"text"`
	RetainedOffsets []int64      `json:"retainedOffsets,omitempty"`
	LoadedTools     []string     `json:"loadedTools,omitempty"`
	Model           *ModelChoice `json:"model,omitempty"`
	Timing          *Timing      `json:"timing,omitempty"`
	Usage           *Usage       `json:"usage,omitempty"`
}

// Validate 检查上下文压缩摘要载荷的最小格式完整性。
func (s Summary) Validate() error {
	if s.Text == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "summary.text", ErrParamReason: "invalid"},
			errors.New("summary text is required"),
		)
	}
	return nil
}

// ModelRequestError 记录执行失败的单次实际模型请求事实（含失败原因与部分流式输出）。
type ModelRequestError struct {
	Stage   ModelRequestStage `json:"stage"`
	Error   Failure           `json:"error"`
	Partial []ContentBlock    `json:"partial,omitempty"`
	Timing  *Timing           `json:"timing,omitempty"`
}

// Validate 检查失败模型请求记录的最小格式完整性。
func (e ModelRequestError) Validate() error {
	if e.Stage == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "modelRequestError.stage", ErrParamReason: "invalid"},
			errors.New("model request error stage is required"),
		)
	}
	if e.Error.Code == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "modelRequestError.error.code", ErrParamReason: "invalid"},
			errors.New("model request error code is required"),
		)
	}
	for _, block := range e.Partial {
		if err := block.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// ModelRequestInterrupted 记录被主动中止或取消的单次实际模型请求事实（不含 Failure）。
type ModelRequestInterrupted struct {
	Stage   ModelRequestStage `json:"stage"`
	Partial []ContentBlock    `json:"partial,omitempty"`
	Timing  *Timing           `json:"timing,omitempty"`
}

// Validate 检查中止模型请求记录的最小格式完整性。
func (i ModelRequestInterrupted) Validate() error {
	if i.Stage == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "modelRequestInterrupted.stage", ErrParamReason: "invalid"},
			errors.New("model request interrupted stage is required"),
		)
	}
	for _, block := range i.Partial {
		if err := block.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// RunSummary 记录单次 Run 结束时的本次统计与截至本次结束的全历史累计前缀和。
type RunSummary struct {
	Outcome    RunOutcome  `json:"outcome"`
	DurationMS int64       `json:"durationMs"`
	Error      *Failure    `json:"error,omitempty"`
	Run        RunStats    `json:"run"`
	Total      AgentTotals `json:"total"`
}

// Validate 检查 Run 结算记录的最小格式完整性。
func (r RunSummary) Validate() error {
	if !r.Outcome.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "runSummary.outcome", ErrParamReason: "invalid"},
			errors.New("run summary outcome is invalid"),
		)
	}
	if r.Error != nil && r.Error.Code == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "runSummary.error.code", ErrParamReason: "invalid"},
			errors.New("run summary error code is required"),
		)
	}
	return nil
}

// HistoryEntry 是单条带物理字节偏移的业务历史项，Offset 由存储层赋予且不落盘。
// 一经存储层写入并赋予 Offset 即视为只读不可变值，严禁原地修改载荷指针或切片。
type HistoryEntry struct {
	Offset                  int64                    `json:"-"`
	Kind                    HistoryKind              `json:"kind"`
	At                      time.Time                `json:"at"`
	Message                 *Message                 `json:"message,omitempty"`
	Summary                 *Summary                 `json:"summary,omitempty"`
	ModelRequestError       *ModelRequestError       `json:"error,omitempty"`
	ModelRequestInterrupted *ModelRequestInterrupted `json:"interrupted,omitempty"`
	RunSummary              *RunSummary              `json:"runSummary,omitempty"`
}

// NewMessageEntry 构造 message 类型的历史条目。
func NewMessageEntry(at time.Time, message Message) HistoryEntry {
	return HistoryEntry{
		Kind:    HistoryKindMessage,
		At:      at.UTC(),
		Message: &message,
	}
}

// NewSummaryEntry 构造 summary 类型的历史条目。
func NewSummaryEntry(at time.Time, summary Summary) HistoryEntry {
	return HistoryEntry{
		Kind:    HistoryKindSummary,
		At:      at.UTC(),
		Summary: &summary,
	}
}

// NewModelRequestErrorEntry 构造 error 类型的历史条目。
func NewModelRequestErrorEntry(at time.Time, modelErr ModelRequestError) HistoryEntry {
	return HistoryEntry{
		Kind:              HistoryKindError,
		At:                at.UTC(),
		ModelRequestError: &modelErr,
	}
}

// NewModelRequestInterruptedEntry 构造 interrupted 类型的历史条目。
func NewModelRequestInterruptedEntry(at time.Time, interrupted ModelRequestInterrupted) HistoryEntry {
	return HistoryEntry{
		Kind:                    HistoryKindInterrupted,
		At:                      at.UTC(),
		ModelRequestInterrupted: &interrupted,
	}
}

// NewRunSummaryEntry 构造 run_summary 类型的历史条目。
func NewRunSummaryEntry(at time.Time, runSummary RunSummary) HistoryEntry {
	return HistoryEntry{
		Kind:       HistoryKindRunSummary,
		At:         at.UTC(),
		RunSummary: &runSummary,
	}
}

// Validate 检查历史条目的时间戳、Kind 与五选一载荷指针严格一一对应。
func (e HistoryEntry) Validate() error {
	if e.At.IsZero() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "entry.at", ErrParamReason: "invalid"},
			errors.New("history entry timestamp is required"),
		)
	}
	switch e.Kind {
	case HistoryKindMessage:
		if e.Message == nil || e.Summary != nil ||
			e.ModelRequestError != nil || e.ModelRequestInterrupted != nil || e.RunSummary != nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "entry.message", ErrParamReason: "payload_mismatch"},
				errors.New("message entry must carry only message payload"),
			)
		}
		return e.Message.Validate()

	case HistoryKindSummary:
		if e.Summary == nil || e.Message != nil ||
			e.ModelRequestError != nil || e.ModelRequestInterrupted != nil || e.RunSummary != nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "entry.summary", ErrParamReason: "payload_mismatch"},
				errors.New("summary entry must carry only summary payload"),
			)
		}
		return e.Summary.Validate()

	case HistoryKindError:
		if e.ModelRequestError == nil || e.Message != nil ||
			e.Summary != nil || e.ModelRequestInterrupted != nil || e.RunSummary != nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "entry.error", ErrParamReason: "payload_mismatch"},
				errors.New("error entry must carry only model request error payload"),
			)
		}
		return e.ModelRequestError.Validate()

	case HistoryKindInterrupted:
		if e.ModelRequestInterrupted == nil || e.Message != nil ||
			e.Summary != nil || e.ModelRequestError != nil || e.RunSummary != nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "entry.interrupted", ErrParamReason: "payload_mismatch"},
				errors.New("interrupted entry must carry only model request interrupted payload"),
			)
		}
		return e.ModelRequestInterrupted.Validate()

	case HistoryKindRunSummary:
		if e.RunSummary == nil || e.Message != nil ||
			e.Summary != nil || e.ModelRequestError != nil || e.ModelRequestInterrupted != nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "entry.runSummary", ErrParamReason: "payload_mismatch"},
				errors.New("run_summary entry must carry only run summary payload"),
			)
		}
		return e.RunSummary.Validate()

	default:
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "entry.kind", ErrParamReason: "invalid"},
			errors.New("history entry kind is invalid"),
		)
	}
}

// WithoutReasoningState 返回剥离 reasoning_state 内容块后的只读副本，供向宿主与前端推送前脱敏。
func (e HistoryEntry) WithoutReasoningState() HistoryEntry {
	switch e.Kind {
	case HistoryKindMessage:
		if e.Message == nil {
			return e
		}
		filtered := FilterOutReasoningState(e.Message.Content)
		if len(filtered) == len(e.Message.Content) {
			return e
		}
		msgCopy := *e.Message
		msgCopy.Content = filtered
		e.Message = &msgCopy
		return e

	case HistoryKindError:
		if e.ModelRequestError == nil {
			return e
		}
		filtered := FilterOutReasoningState(e.ModelRequestError.Partial)
		if len(filtered) == len(e.ModelRequestError.Partial) {
			return e
		}
		errCopy := *e.ModelRequestError
		errCopy.Partial = filtered
		e.ModelRequestError = &errCopy
		return e

	case HistoryKindInterrupted:
		if e.ModelRequestInterrupted == nil {
			return e
		}
		filtered := FilterOutReasoningState(e.ModelRequestInterrupted.Partial)
		if len(filtered) == len(e.ModelRequestInterrupted.Partial) {
			return e
		}
		intCopy := *e.ModelRequestInterrupted
		intCopy.Partial = filtered
		e.ModelRequestInterrupted = &intCopy
		return e

	default:
		return e
	}
}
