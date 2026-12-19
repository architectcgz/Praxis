package core

import "time"

// DefaultC2CRoomID 是主伴侣私聊房间的固定标识。
const DefaultC2CRoomID = "c2c-main"

// RoomKind 标识房间运行形态：私聊伴侣、多智能体群聊房间或隔离定时任务。
type RoomKind string

const (
	RoomC2C   RoomKind = "c2c"
	RoomGroup RoomKind = "group"
	RoomJob   RoomKind = "job"
)

// Valid 判断房间类型是否为受支持枚举值。
func (k RoomKind) Valid() bool {
	switch k {
	case RoomC2C, RoomGroup, RoomJob:
		return true
	default:
		return false
	}
}

// ApprovalMode 标识交互式对话中的工具审批策略。
type ApprovalMode string

const (
	ApprovalAsk    ApprovalMode = "ask"
	ApprovalAuto   ApprovalMode = "auto"
	ApprovalBypass ApprovalMode = "bypass"
)

// Valid 判断工具审批策略是否为受支持枚举值。
func (m ApprovalMode) Valid() bool {
	switch m {
	case ApprovalAsk, ApprovalAuto, ApprovalBypass:
		return true
	default:
		return false
	}
}

// ScheduleApprovalPolicy 标识无人值守定时任务的工具放行策略（绝不阻塞在人工 ask）。
type ScheduleApprovalPolicy string

const (
	ScheduleReadOnly  ScheduleApprovalPolicy = "readonly"
	ScheduleAllowlist ScheduleApprovalPolicy = "allowlist"
	ScheduleBypass    ScheduleApprovalPolicy = "bypass"
)

// Valid 判断定时任务审批策略是否为受支持枚举值。
func (p ScheduleApprovalPolicy) Valid() bool {
	switch p {
	case ScheduleReadOnly, ScheduleAllowlist, ScheduleBypass:
		return true
	default:
		return false
	}
}

// ScheduleKind 标识定时任务的触发模式：一次性定时或 5 段 Cron 周期任务。
type ScheduleKind string

const (
	ScheduleOnce ScheduleKind = "once"
	ScheduleCron ScheduleKind = "cron"
)

// Valid 判断定时任务触发模式是否为受支持枚举值。
func (k ScheduleKind) Valid() bool {
	switch k {
	case ScheduleOnce, ScheduleCron:
		return true
	default:
		return false
	}
}

// RoomMeta 描述持久化在 SQLite 中的房间元数据与当前活跃段状态。
type RoomMeta struct {
	ID            string        `json:"id"`
	Alias         string        `json:"alias,omitempty"`
	Kind          RoomKind      `json:"kind"`
	WorkDir       string        `json:"workDir"`
	ApprovalMode  *ApprovalMode `json:"approvalMode,omitempty"`
	ActiveSegment int           `json:"activeSegment"`
	ActiveModel   string        `json:"activeModel,omitempty"`
	Members       []string      `json:"members,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
}

// RoomBinding 将外部消息渠道（含不同 QQ Bot AppID 下的 group_openid）映射到统一逻辑房间。
type RoomBinding struct {
	ChannelType    string    `json:"channelType"`
	BotID          string    `json:"botId"`
	ExternalChatID string    `json:"externalChatId"`
	RoomID         string    `json:"roomId"`
	OwnerMemberID  string    `json:"ownerMemberId,omitempty"`
	BoundAt        time.Time `json:"boundAt"`
}

// RoomStatusKind 表示单个房间运行时的即时状态枚举。
type RoomStatusKind string

const (
	RoomIdle            RoomStatusKind = "idle"
	RoomRunning         RoomStatusKind = "running"
	RoomWaitingApproval RoomStatusKind = "waiting_approval"
	RoomCompacting      RoomStatusKind = "compacting"
)

// PendingApproval 描述当前挂起等待主人确认的单个工具调用审批项。
type PendingApproval struct {
	ApprovalID string    `json:"approvalId"`
	ShortID    string    `json:"shortId"`
	RoomID     string    `json:"roomId"`
	RunID      string    `json:"runId"`
	AgentID    string    `json:"agentId"`
	CallID     string    `json:"callId"`
	ToolName   string    `json:"toolName"`
	Summary    string    `json:"summary"`
	RawPreview string    `json:"rawPreview,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// RoomStatus 是房间控制面返回的无阻塞只读状态快照。
type RoomStatus struct {
	RoomID    string           `json:"roomId"`
	Kind      RoomStatusKind   `json:"kind"`
	AgentID   string           `json:"agentId,omitempty"`
	Speaker   string           `json:"speaker,omitempty"`
	Turn      int              `json:"turn,omitempty"`
	Pending   *PendingApproval `json:"pending,omitempty"`
	UpdatedAt time.Time        `json:"updatedAt,omitzero"`
}

// Schedule 描述持久化在 SQLite 中的定时提醒或周期任务配置与调度游标。
type Schedule struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Kind           ScheduleKind           `json:"kind"`
	CronExpr       string                 `json:"cronExpr,omitempty"`
	RunAt          time.Time              `json:"runAt,omitzero"`
	Timezone       string                 `json:"timezone"`
	Prompt         string                 `json:"prompt"`
	AgentID        string                 `json:"agentId"`
	TargetRoomID   string                 `json:"targetRoomId"`
	ApprovalPolicy ScheduleApprovalPolicy `json:"approvalPolicy"`
	Enabled        bool                   `json:"enabled"`
	NextRunAt      time.Time              `json:"nextRunAt,omitzero"`
	LastRunAt      time.Time              `json:"lastRunAt,omitzero"`
	LastStatus     string                 `json:"lastStatus,omitempty"`
	CreatedAt      time.Time              `json:"createdAt"`
	UpdatedAt      time.Time              `json:"updatedAt"`
}
