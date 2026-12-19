package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	"praxis/internal/config"
	modelctx "praxis/internal/context"
	"praxis/internal/platform"
	"praxis/internal/storage/transcript"
)

const (
	heartbeatNoReplyToken = "[NO_REPLY]"
	heartbeatCallTimeout  = 90 * time.Second
	heartbeatRecentLines  = 12
	defaultHumanSpeaker   = "主人"
)

// UserTurn 描述投递至房间邮箱的一条人类输入及其可选路由、模型覆盖与流式回调。
type UserTurn struct {
	Text            string
	Speaker         string
	MentionedAgents []string
	ModelOverride   string
	MaxHops         int
	OnEvent         func(core.StreamEvent)
}

// AgentReply 记录单轮对话中单个智能体产出的最终文本与消耗统计。
type AgentReply struct {
	AgentID   string
	Speaker   string
	RunID     string
	Text      string
	Outcome   string
	LatencyMS int64
	Usage     core.Usage
}

// TurnOutcome 汇总单次 UserTurn 执行后所有发言智能体的答复列表。
type TurnOutcome struct {
	RoomID  string
	Replies []AgentReply
}

// HeartbeatTick 描述投递至 c2c-main 邮箱的一次主动关怀心跳检查任务。
type HeartbeatTick struct {
	Now            time.Time
	LastUserChatAt time.Time
	MinIdle        time.Duration
	Upcoming       []core.Schedule
	Deliver        func(ctx context.Context, text string) error
}

// HeartbeatOutcome 描述单次主动关怀检查是否真正开口推送及对应 RunID。
type HeartbeatOutcome struct {
	Sent  bool
	Text  string
	RunID string
}

// CompactOutcome 描述手动 /compact 压缩的结果与前后估算 Token 数。
type CompactOutcome struct {
	Changed       bool
	BeforeTokens  int
	AfterTokens   int
	FlushedMemory bool
}

// JobSummaryDelivery 描述定时任务完成后注入目标房间的精简回执载荷。
type JobSummaryDelivery struct {
	ScheduleID   string
	ScheduleName string
	RunID        string
	AgentID      string
	Outcome      string
	SummaryLine  string
	LatencyMS    int64
}

type roomTaskKind uint8

const (
	taskUserTurn roomTaskKind = iota + 1
	taskHeartbeatTick
	taskCompactSegment
	taskResetSegment
	taskChangeWorkDir
	taskChangeApprovalMode
	taskChangeActiveModel
	taskDeliverJobSummary
	taskCloseRoom
)

type roomTask struct {
	kind         roomTaskKind
	ctx          context.Context
	userTurn     UserTurn
	heartbeat    HeartbeatTick
	focus        string
	workDir      string
	approvalMode *core.ApprovalMode
	modelRef     string
	jobSummary   JobSummaryDelivery

	turnReply      chan turnReplyMsg
	heartbeatReply chan heartbeatReplyMsg
	compactReply   chan compactReplyMsg
	resetReply     chan resetReplyMsg
	errReply       chan error
}

type turnReplyMsg struct {
	out TurnOutcome
	err error
}

type heartbeatReplyMsg struct {
	out HeartbeatOutcome
	err error
}

type compactReplyMsg struct {
	out CompactOutcome
	err error
}

type resetReplyMsg struct {
	segment int
	err     error
}

// Room 是单个活跃房间的单协程 Actor：串行化所有状态变更与对话运行，独占至多 1 个打开的 JSONL 文件句柄。
type Room struct {
	id     string
	engine *Engine
	inbox  chan roomTask
	done   chan struct{}
	floor  *FloorController

	// 以下字段仅由房间单协程读写，无需加锁。
	meta             core.RoomMeta
	log              *transcript.RoomLog
	activeRecords    []core.TranscriptRecord
	lastCompactedSeq int64

	// ctrlMu 仅保护控制面短锁快照与取消句柄，严禁持锁执行 I/O 或模型调用。
	ctrlMu       sync.Mutex
	metaSnapshot core.RoomMeta
	status       core.RoomStatus
	activeCancel context.CancelCauseFunc
	lastActive   time.Time
	closing      bool
}

// openRoomTranscript 在无锁状态下打开房间 JSONL 日志并收口崩溃遗留的未完成运行。
func (e *Engine) openRoomTranscript(
	meta core.RoomMeta,
) (*transcript.RoomLog, []core.TranscriptRecord, error) {
	roomLog, opened, err := e.deps.Transcripts.OpenRoomLog(meta)
	if err != nil {
		return nil, nil, err
	}

	activeRecords := opened.ActiveRecords
	if opened.UnfinishedRun != nil {
		sealed, sealErr := sealUnfinishedRun(roomLog, opened.UnfinishedRun)
		if sealErr != nil {
			_ = roomLog.Close()
			return nil, nil, sealErr
		}
		for _, rec := range sealed {
			if rec.Kind == core.RecordMessage {
				activeRecords = append(activeRecords, rec)
			}
		}
	}
	return roomLog, activeRecords, nil
}

// newRoom 基于已打开的日志与活跃记录构造房间 Actor 实例（不执行 I/O，不启动协程）。
func (e *Engine) newRoom(
	meta core.RoomMeta,
	roomLog *transcript.RoomLog,
	activeRecords []core.TranscriptRecord,
) *Room {
	now := time.Now().UTC()
	var floor *FloorController
	if meta.Kind == core.RoomGroup {
		floor = NewFloorController()
	}

	return &Room{
		id:            meta.ID,
		engine:        e,
		inbox:         make(chan roomTask, defaultRoomInboxCap),
		done:          make(chan struct{}),
		floor:         floor,
		meta:          cloneRoomMeta(meta),
		log:           roomLog,
		activeRecords: activeRecords,
		metaSnapshot:  cloneRoomMeta(meta),
		status: core.RoomStatus{
			RoomID:    meta.ID,
			Kind:      core.RoomIdle,
			UpdatedAt: now,
		},
		lastActive: now,
	}
}

// SubmitUserTurn 将人类消息投递至房间邮箱；群聊房间投递前立即抢占排队的智能体接力。
func (r *Room) SubmitUserTurn(ctx context.Context, turn UserTurn) (TurnOutcome, error) {
	if strings.TrimSpace(turn.Text) == "" {
		return TurnOutcome{}, core.NewError(
			core.ErrInvalidInput,
			"发送内容不能为空。",
			errors.New("user turn text is empty"),
		)
	}
	if r.floor != nil {
		r.floor.Preempt()
	}
	reply := make(chan turnReplyMsg, 1)
	task := roomTask{
		kind:      taskUserTurn,
		ctx:       ctx,
		userTurn:  turn,
		turnReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return TurnOutcome{}, err
	}
	select {
	case msg := <-reply:
		return msg.out, msg.err
	case <-r.done:
		return TurnOutcome{}, roomClosedError(r.id)
	case <-ctx.Done():
		return TurnOutcome{}, ctx.Err()
	}
}

// SubmitHeartbeat 将主动关怀心跳检查投递至房间邮箱串行处理。
func (r *Room) SubmitHeartbeat(
	ctx context.Context,
	tick HeartbeatTick,
) (HeartbeatOutcome, error) {
	reply := make(chan heartbeatReplyMsg, 1)
	task := roomTask{
		kind:           taskHeartbeatTick,
		ctx:            ctx,
		heartbeat:      tick,
		heartbeatReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return HeartbeatOutcome{}, err
	}
	select {
	case msg := <-reply:
		return msg.out, msg.err
	case <-r.done:
		return HeartbeatOutcome{}, roomClosedError(r.id)
	case <-ctx.Done():
		return HeartbeatOutcome{}, ctx.Err()
	}
}

// CompactSegment 在房间邮箱内串行执行手动上下文压缩。
func (r *Room) CompactSegment(ctx context.Context, focus string) (CompactOutcome, error) {
	reply := make(chan compactReplyMsg, 1)
	task := roomTask{
		kind:         taskCompactSegment,
		ctx:          ctx,
		focus:        focus,
		compactReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return CompactOutcome{}, err
	}
	select {
	case msg := <-reply:
		return msg.out, msg.err
	case <-r.done:
		return CompactOutcome{}, roomClosedError(r.id)
	case <-ctx.Done():
		return CompactOutcome{}, ctx.Err()
	}
}

// ResetSegment 在房间邮箱内串行执行 /new，关闭旧分段文件并切换至新分段。
func (r *Room) ResetSegment(ctx context.Context) (int, error) {
	reply := make(chan resetReplyMsg, 1)
	task := roomTask{
		kind:       taskResetSegment,
		ctx:        ctx,
		resetReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return 0, err
	}
	select {
	case msg := <-reply:
		return msg.segment, msg.err
	case <-r.done:
		return 0, roomClosedError(r.id)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// ChangeWorkDir 在房间邮箱内串行校验并切换工作目录。
func (r *Room) ChangeWorkDir(ctx context.Context, workDir string) error {
	reply := make(chan error, 1)
	task := roomTask{
		kind:     taskChangeWorkDir,
		ctx:      ctx,
		workDir:  workDir,
		errReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-r.done:
		return roomClosedError(r.id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ChangeApprovalMode 在房间邮箱内串行更新审批模式覆盖。
func (r *Room) ChangeApprovalMode(ctx context.Context, mode *core.ApprovalMode) error {
	var copied *core.ApprovalMode
	if mode != nil {
		v := *mode
		copied = &v
	}
	reply := make(chan error, 1)
	task := roomTask{
		kind:         taskChangeApprovalMode,
		ctx:          ctx,
		approvalMode: copied,
		errReply:     reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-r.done:
		return roomClosedError(r.id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ChangeActiveModel 在房间邮箱内串行切换模型覆盖。
func (r *Room) ChangeActiveModel(ctx context.Context, modelRef string) error {
	reply := make(chan error, 1)
	task := roomTask{
		kind:     taskChangeActiveModel,
		ctx:      ctx,
		modelRef: modelRef,
		errReply: reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-r.done:
		return roomClosedError(r.id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DeliverJobSummary 在房间邮箱内串行追加单条精简的定时任务完成摘要。
func (r *Room) DeliverJobSummary(ctx context.Context, summary JobSummaryDelivery) error {
	reply := make(chan error, 1)
	task := roomTask{
		kind:       taskDeliverJobSummary,
		ctx:        ctx,
		jobSummary: summary,
		errReply:   reply,
	}
	if err := r.enqueue(ctx, task); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-r.done:
		return roomClosedError(r.id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CancelActive 无阻塞取消当前正在运行的轮次并清空群聊排队的后续接力。
func (r *Room) CancelActive() bool {
	if r.floor != nil {
		r.floor.Preempt()
	}
	r.ctrlMu.Lock()
	cancel := r.activeCancel
	r.ctrlMu.Unlock()
	if cancel != nil {
		cancel(context.Canceled)
		return true
	}
	return false
}

// Status 返回当前房间的无阻塞只读状态快照（等待审批时附带最新挂起审批项）。
func (r *Room) Status() core.RoomStatus {
	r.ctrlMu.Lock()
	st := r.status
	r.ctrlMu.Unlock()

	if st.Pending == nil {
		if pending := r.engine.deps.Approval.FirstPendingForRoom(r.id); pending != nil {
			st.Kind = core.RoomWaitingApproval
			st.Pending = pending
		}
	}
	return st
}

// Meta 返回当前房间元数据的无阻塞只读快照。
func (r *Room) Meta() core.RoomMeta {
	r.ctrlMu.Lock()
	defer r.ctrlMu.Unlock()
	return cloneRoomMeta(r.metaSnapshot)
}

func (r *Room) isClosing() bool {
	r.ctrlMu.Lock()
	defer r.ctrlMu.Unlock()
	return r.closing
}

func (r *Room) markClosing() {
	r.ctrlMu.Lock()
	r.closing = true
	r.ctrlMu.Unlock()
}

func (r *Room) tryMarkIdleClosing(now time.Time, ttl time.Duration) bool {
	r.ctrlMu.Lock()
	defer r.ctrlMu.Unlock()
	if r.closing || r.status.Kind != core.RoomIdle || len(r.inbox) > 0 {
		return false
	}
	if now.Sub(r.lastActive) < ttl {
		return false
	}
	r.closing = true
	return true
}

func (r *Room) requestClose() {
	r.markClosing()
	select {
	case r.inbox <- roomTask{kind: taskCloseRoom}:
	default:
		go func() {
			select {
			case r.inbox <- roomTask{kind: taskCloseRoom}:
			case <-r.done:
			}
		}()
	}
}

func (r *Room) enqueue(ctx context.Context, task roomTask) error {
	if r.isClosing() {
		return roomClosedError(r.id)
	}
	select {
	case r.inbox <- task:
		return nil
	case <-r.done:
		return roomClosedError(r.id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Room) run() {
	defer func() {
		r.closeLog()
		r.drainInbox()
		r.engine.removeClosedRoom(r)
		close(r.done)
	}()

	for task := range r.inbox {
		if task.kind == taskCloseRoom {
			return
		}
		r.handleTask(task)
		if r.isClosing() && len(r.inbox) == 0 {
			return
		}
	}
}

func (r *Room) handleTask(task roomTask) {
	switch task.kind {
	case taskUserTurn:
		out, err := r.handleUserTurn(task.ctx, task.userTurn)
		task.turnReply <- turnReplyMsg{out: out, err: err}
	case taskHeartbeatTick:
		out, err := r.handleHeartbeatTick(task.ctx, task.heartbeat)
		task.heartbeatReply <- heartbeatReplyMsg{out: out, err: err}
	case taskCompactSegment:
		out, err := r.handleCompactSegment(task.ctx, task.focus)
		task.compactReply <- compactReplyMsg{out: out, err: err}
	case taskResetSegment:
		seg, err := r.handleResetSegment(task.ctx)
		task.resetReply <- resetReplyMsg{segment: seg, err: err}
	case taskChangeWorkDir:
		task.errReply <- r.handleChangeWorkDir(task.ctx, task.workDir)
	case taskChangeApprovalMode:
		task.errReply <- r.handleChangeApprovalMode(task.ctx, task.approvalMode)
	case taskChangeActiveModel:
		task.errReply <- r.handleChangeActiveModel(task.ctx, task.modelRef)
	case taskDeliverJobSummary:
		task.errReply <- r.handleDeliverJobSummary(task.ctx, task.jobSummary)
	}
}

func (r *Room) handleUserTurn(ctx context.Context, turn UserTurn) (TurnOutcome, error) {
	if err := ctx.Err(); err != nil {
		return TurnOutcome{}, err
	}

	turnCtx, cancel := context.WithCancelCause(ctx)
	r.setActiveCancel(cancel)
	defer func() {
		r.clearActiveCancel()
		cancel(nil)
		r.setIdle()
	}()

	snap := r.engine.snapshot()
	members := resolveRoomMembers(snap, r.meta.Members)
	if len(members) == 0 {
		return TurnOutcome{}, core.NewError(
			core.ErrNotFound,
			"当前房间没有可用的智能体成员。",
			errors.New("no available agent members in room"),
		)
	}

	speaker := strings.TrimSpace(turn.Speaker)
	if speaker == "" {
		speaker = defaultHumanSpeaker
	}

	var (
		queue     []string
		reason    string
		preempted <-chan struct{}
	)
	if r.meta.Kind == core.RoomGroup && r.floor != nil {
		preempted = r.floor.BeginTurn()
		queue, reason = r.floor.SelectInitialSpeakers(turn.MentionedAgents, turn.Text, members)
	} else {
		queue = []string{members[0].ID}
		reason = "c2c_primary"
	}

	userRec := core.TranscriptRecord{
		Kind:     core.RecordMessage,
		At:       time.Now().UTC(),
		Role:     core.RoleUser,
		Speaker:  speaker,
		Origin:   core.OriginUser,
		Mentions: slices.Clone(queue),
		Blocks:   []core.ContentBlock{core.TextBlock(turn.Text)},
	}
	writtenUser, err := r.log.AppendAndSync(userRec)
	if err != nil {
		return TurnOutcome{}, err
	}
	r.activeRecords = append(r.activeRecords, writtenUser)
	r.touchActivity()

	maxHops := 1
	var replyPace time.Duration
	var turnTimeout time.Duration
	if r.meta.Kind == core.RoomGroup {
		maxHops = 4
		if snap != nil {
			if snap.Rooms.DefaultMaxHops > 0 {
				maxHops = snap.Rooms.DefaultMaxHops
			}
			replyPace = snap.Rooms.ReplyPace
			turnTimeout = snap.Rooms.TurnTimeout
		}
		if turn.MaxHops > 0 {
			maxHops = turn.MaxHops
		}
	} else if snap != nil {
		turnTimeout = snap.Rooms.TurnTimeout
	}

	memberByID := make(map[string]core.AgentDefinition, len(members))
	for _, m := range members {
		memberByID[m.ID] = m
	}

	outcome := TurnOutcome{RoomID: r.id}
	hop := 0
	prevAgent := ""

	for len(queue) > 0 && hop < maxHops {
		if turnCtx.Err() != nil || isClosed(preempted) {
			break
		}
		agentID := queue[0]
		queue = queue[1:]

		agent, ok := memberByID[agentID]
		if !ok {
			continue
		}

		if hop > 0 && r.floor != nil {
			if !r.floor.WaitPace(turnCtx, replyPace, preempted) {
				break
			}
		}

		hop++
		origin := core.OriginUser
		if hop > 1 {
			origin = core.OriginHandoff
		}
		runID := platform.NewRunID()
		if r.meta.Kind == core.RoomGroup {
			_, _ = r.log.Append(core.TranscriptRecord{
				Kind:       core.RecordTrace,
				At:         time.Now().UTC(),
				RunID:      runID,
				AgentID:    agent.ID,
				TraceEvent: "floor",
				TraceData: map[string]any{
					"from":   prevAgent,
					"to":     agent.ID,
					"reason": reason,
					"hop":    hop,
				},
			})
		}

		runRes, prepErr := r.executeAgentRun(
			turnCtx,
			snap,
			agent,
			members,
			turn,
			runID,
			origin,
			turnTimeout,
			r.meta.Kind == core.RoomGroup && hop > 1,
		)
		if prepErr != nil {
			return outcome, prepErr
		}
		r.activeRecords = runRes.ActiveRecords
		r.lastCompactedSeq = runRes.LastCompactedSeq

		if runRes.Passed {
			_, _ = r.log.Append(core.TranscriptRecord{
				Kind:       core.RecordTrace,
				At:         time.Now().UTC(),
				RunID:      runID,
				AgentID:    agent.ID,
				TraceEvent: "floor",
				TraceData: map[string]any{
					"from":   agent.ID,
					"reason": "pass",
					"hop":    hop,
				},
			})
			prevAgent = agent.ID
			continue
		}

		outcome.Replies = append(outcome.Replies, AgentReply{
			AgentID:   runRes.AgentID,
			Speaker:   runRes.Speaker,
			RunID:     runRes.RunID,
			Text:      runRes.FinalText,
			Outcome:   runRes.Outcome,
			LatencyMS: runRes.LatencyMS,
			Usage:     runRes.Usage,
		})

		if runRes.Err != nil {
			return outcome, runRes.Err
		}

		if r.meta.Kind == core.RoomGroup && r.floor != nil && hop < maxHops && !isClosed(preempted) {
			handoffs := r.floor.ExtractHandoffs(runRes.FinalText, agent.ID, members)
			for _, targetID := range handoffs {
				if !slices.Contains(queue, targetID) {
					queue = append(queue, targetID)
					reason = "agent_handoff"
				}
			}
		}
		prevAgent = agent.ID
	}

	r.touchActivity()
	return outcome, turnCtx.Err()
}

func (r *Room) executeAgentRun(
	ctx context.Context,
	snap *config.Snapshot,
	agent core.AgentDefinition,
	members []core.AgentDefinition,
	turn UserTurn,
	runID string,
	origin string,
	turnTimeout time.Duration,
	suppressPass bool,
) (RunResult, error) {
	model, err := r.engine.resolveModel(snap, turn.ModelOverride, r.meta.ActiveModel, agent)
	if err != nil {
		return RunResult{}, err
	}
	built, err := r.engine.buildPrompt(ctx, PromptBuildRequest{
		Room:       cloneRoomMeta(r.meta),
		Agent:      agent,
		WorkDir:    r.meta.WorkDir,
		RoomRoster: members,
	})
	if err != nil {
		return RunResult{}, err
	}

	toolSet := r.engine.deps.Tools.SnapshotForAgent(agent, built.ExtraTools...)
	dataRoot := ""
	approvalCfg := r.approvalConfig(snap)
	var catalog *core.ModelCatalog
	if snap != nil {
		dataRoot = snap.Root.Root
		catalog = snap.Catalog
	}

	runGate := r.engine.deps.Approval.ForRun(approval.RunContext{
		WorkDir:   r.meta.WorkDir,
		UserInput: turn.Text,
		Model:     model,
		Catalog:   catalog,
		Config:    approvalCfg,
		RoomModeOverride: func() *core.ApprovalMode {
			return r.Meta().ApprovalMode
		},
		Emit: turn.OnEvent,
		OnPending: func(p *core.PendingApproval) {
			r.updatePendingStatus(agent, p)
		},
		Review:              makeReviewFunc(r.engine.deps.Model),
		AsyncPromptDelivery: r.engine.deps.AsyncPromptDelivery,
	})

	loop := RunLoop{
		Model:      r.engine.deps.Model,
		Executor:   r.engine.deps.Executor,
		Compressor: r.engine.deps.Compressor,
		Spill:      r.engine.deps.Spill,
	}

	res := loop.Execute(ctx, r.activeRecords, RunOptions{
		Room:              cloneRoomMeta(r.meta),
		Agent:             agent,
		Model:             model,
		SystemPrompt:      built.SystemPrompt,
		Tools:             toolSet,
		AllowedSkillDirs:  built.AllowedSkillDirs,
		DataRoot:          dataRoot,
		UserInput:         turn.Text,
		Origin:            origin,
		RunID:             runID,
		TurnTimeout:       turnTimeout,
		SuppressPassToken: suppressPass,
		LastCompactedSeq:  r.lastCompactedSeq,
		Authorizer:        runGate,
		OnEvent:           turn.OnEvent,
		OnStatus:          r.setStatus,
		Persist:           r.persistToLog,
	})
	return res, nil
}

func (r *Room) handleHeartbeatTick(
	ctx context.Context,
	tick HeartbeatTick,
) (HeartbeatOutcome, error) {
	// 邮箱内已有排队任务（如刚到达的用户消息）时立即静默放弃，零 JSONL 污染。
	if len(r.inbox) > 0 || ctx.Err() != nil {
		return HeartbeatOutcome{Sent: false}, nil
	}
	if tick.MinIdle > 0 && !tick.LastUserChatAt.IsZero() && time.Since(tick.LastUserChatAt) < tick.MinIdle {
		return HeartbeatOutcome{Sent: false}, nil
	}

	snap := r.engine.snapshot()
	members := resolveRoomMembers(snap, r.meta.Members)
	if len(members) == 0 || r.engine.deps.Model == nil {
		return HeartbeatOutcome{Sent: false}, nil
	}
	agent := members[0]
	model, err := r.engine.resolveModel(snap, "", r.meta.ActiveModel, agent)
	if err != nil {
		return HeartbeatOutcome{Sent: false}, nil
	}

	now := tick.Now
	if now.IsZero() {
		now = time.Now()
	}
	extraRules := "## Proactive Check-In Rules\n" +
		"- Quietly decide whether there is a thoughtful, natural reason to message the owner right now.\n" +
		"- Only send a short, warm, specific check-in (1-3 sentences) in the owner's language if genuinely welcome.\n" +
		"- If reaching out now would feel forced or repetitive, respond with EXACTLY: [NO_REPLY]"

	built, err := r.engine.buildPrompt(ctx, PromptBuildRequest{
		Room:      cloneRoomMeta(r.meta),
		Agent:     agent,
		WorkDir:   r.meta.WorkDir,
		ExtraNote: extraRules,
	})
	if err != nil {
		return HeartbeatOutcome{Sent: false}, err
	}

	userPrompt := buildHeartbeatPrompt(now, r.activeRecords, tick.Upcoming)
	hbCtx, cancel := context.WithCancelCause(ctx)
	hbTimerCtx, timerCancel := context.WithTimeout(hbCtx, heartbeatCallTimeout)
	r.setActiveCancel(cancel)
	defer func() {
		r.clearActiveCancel()
		timerCancel()
		cancel(nil)
	}()

	resp, err := r.engine.deps.Model.Complete(hbTimerCtx, ModelRequest{
		Model:        model,
		SystemPrompt: built.SystemPrompt,
		Messages: []core.TranscriptRecord{{
			Kind:   core.RecordMessage,
			Role:   core.RoleUser,
			Blocks: []core.ContentBlock{core.TextBlock(userPrompt)},
		}},
	})
	if err != nil {
		return HeartbeatOutcome{Sent: false}, err
	}

	reply := strings.TrimSpace(resp.Text)
	if reply == "" || strings.Contains(reply, heartbeatNoReplyToken) {
		slog.Info("proactive heartbeat stayed silent", "roomId", r.id)
		return HeartbeatOutcome{Sent: false}, nil
	}

	// 发送前再次检查邮箱是否有主人新消息排队，防止并发撞车。
	if len(r.inbox) > 0 || ctx.Err() != nil {
		return HeartbeatOutcome{Sent: false}, nil
	}

	if tick.Deliver != nil {
		if err := tick.Deliver(ctx, reply); err != nil {
			return HeartbeatOutcome{Sent: false}, err
		}
	}

	runID := platform.NewRunID()
	speaker := agent.Name
	if speaker == "" {
		speaker = agent.ID
	}
	var tokens *core.Usage
	if resp.Usage.HasUsage() {
		u := resp.Usage
		tokens = &u
	}
	marker := fmt.Sprintf("[Proactive check-in at %s]", now.Format("2006-01-02 15:04"))
	utcNow := time.Now().UTC()

	batch := []core.TranscriptRecord{
		{
			Kind:   core.RecordMessage,
			At:     utcNow,
			RunID:  runID,
			Role:   core.RoleUser,
			Origin: core.OriginProactive,
			Blocks: []core.ContentBlock{core.TextBlock(marker)},
		},
		{
			Kind:       core.RecordMessage,
			At:         utcNow,
			RunID:      runID,
			Turn:       1,
			Role:       core.RoleAssistant,
			AgentID:    agent.ID,
			Speaker:    speaker,
			Origin:     core.OriginProactive,
			Model:      model.Ref(),
			StopReason: resp.StopReason,
			LatencyMS:  resp.Timings.TotalMS,
			TTFTMS:     resp.Timings.TTFTMS,
			Tokens:     tokens,
			Blocks:     []core.ContentBlock{core.TextBlock(reply)},
		},
		{
			Kind:      core.RecordRunEnd,
			At:        utcNow,
			RunID:     runID,
			AgentID:   agent.ID,
			Outcome:   core.OutcomeCompleted,
			Turns:     1,
			LatencyMS: resp.Timings.TotalMS,
			Tokens:    tokens,
		},
	}

	written, err := r.log.AppendBatchAndSync(batch)
	if err != nil {
		slog.Warn("append atomic heartbeat batch failed", "roomId", r.id, "error", err)
	} else {
		for _, rec := range written {
			if rec.Kind == core.RecordMessage {
				r.activeRecords = append(r.activeRecords, rec)
			}
		}
	}
	r.touchActivity()

	return HeartbeatOutcome{
		Sent:  true,
		Text:  reply,
		RunID: runID,
	}, nil
}

func (r *Room) handleCompactSegment(ctx context.Context, focus string) (CompactOutcome, error) {
	if r.engine.deps.Compressor == nil {
		return CompactOutcome{}, core.NewError(
			core.ErrInternal,
			"上下文压缩器未初始化。",
			errors.New("compressor is nil"),
		)
	}
	snap := r.engine.snapshot()
	members := resolveRoomMembers(snap, r.meta.Members)
	if len(members) == 0 {
		return CompactOutcome{}, nil
	}
	agent := members[0]
	model, err := r.engine.resolveModel(snap, "", r.meta.ActiveModel, agent)
	if err != nil {
		return CompactOutcome{}, err
	}
	built, err := r.engine.buildPrompt(ctx, PromptBuildRequest{
		Room:       cloneRoomMeta(r.meta),
		Agent:      agent,
		WorkDir:    r.meta.WorkDir,
		RoomRoster: members,
	})
	if err != nil {
		return CompactOutcome{}, err
	}

	compactCtx, cancel := context.WithCancelCause(ctx)
	r.setActiveCancel(cancel)
	r.setStatus(core.RoomStatus{
		RoomID:    r.id,
		Kind:      core.RoomCompacting,
		AgentID:   agent.ID,
		Speaker:   agent.Name,
		UpdatedAt: time.Now().UTC(),
	})
	defer func() {
		r.clearActiveCancel()
		cancel(nil)
		r.setIdle()
	}()

	toolSet := r.engine.deps.Tools.SnapshotForAgent(agent, built.ExtraTools...)
	loop := RunLoop{Model: r.engine.deps.Model}
	res, err := r.engine.deps.Compressor.Compact(
		compactCtx,
		r.activeRecords,
		modelctx.CompactOptions{
			RoomID:       r.id,
			RoomKind:     r.meta.Kind,
			AgentID:      agent.ID,
			WorkDir:      r.meta.WorkDir,
			Model:        model,
			SystemPrompt: built.SystemPrompt,
			Tools:        toolSet.Definitions(),
			Focus:        focus,
		},
		loop.summaryCaller(nil),
	)
	if err != nil {
		return CompactOutcome{}, err
	}
	if res.Changed {
		written, writeErr := r.log.AppendAndSync(res.Record)
		if writeErr != nil {
			return CompactOutcome{}, writeErr
		}
		r.activeRecords = []core.TranscriptRecord{written}
		r.lastCompactedSeq = written.CompactedThroughSeq
		r.touchActivity()
	}
	return CompactOutcome{
		Changed:       res.Changed,
		BeforeTokens:  res.BeforeTokens,
		AfterTokens:   res.AfterTokens,
		FlushedMemory: res.FlushedMemory,
	}, nil
}

func (r *Room) handleResetSegment(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	nextSeg, err := r.engine.deps.DB.AdvanceRoomSegment(ctx, r.id, now)
	if err != nil {
		return 0, err
	}

	r.closeLog()

	nextMeta := cloneRoomMeta(r.meta)
	nextMeta.ActiveSegment = nextSeg
	nextMeta.UpdatedAt = now
	newLog, opened, openErr := r.engine.deps.Transcripts.OpenRoomLog(nextMeta)
	if openErr != nil {
		return 0, openErr
	}

	r.meta = nextMeta
	r.log = newLog
	r.activeRecords = opened.ActiveRecords
	r.lastCompactedSeq = 0
	r.syncMetaSnapshot()
	return nextSeg, nil
}

func (r *Room) handleChangeWorkDir(ctx context.Context, rawDir string) error {
	snap := r.engine.snapshot()
	baseDir := r.meta.WorkDir
	if baseDir == "" && snap != nil {
		baseDir = snap.Root.HomeDir
	}
	normalized, err := platform.NormalizePath(baseDir, rawDir)
	if err != nil {
		return core.NewError(
			core.ErrInvalidInput,
			"目标工作目录路径格式不合法。",
			fmt.Errorf("normalize workDir %q: %w", rawDir, err),
		)
	}
	if _, err := platform.LstatDir(normalized); err != nil {
		return core.NewError(
			core.ErrInvalidInput,
			"目标工作目录不存在或不是有效目录。",
			fmt.Errorf("inspect workDir %q: %w", normalized, err),
		)
	}

	now := time.Now().UTC()
	if err := r.engine.deps.DB.UpdateRoomWorkDir(ctx, r.id, normalized, now); err != nil {
		return err
	}
	r.meta.WorkDir = normalized
	r.meta.UpdatedAt = now
	r.syncMetaSnapshot()
	return nil
}

func (r *Room) handleChangeApprovalMode(ctx context.Context, mode *core.ApprovalMode) error {
	if mode != nil && !mode.Valid() {
		return core.NewError(
			core.ErrInvalidInput,
			"审批模式仅支持 ask、auto 或 bypass。",
			fmt.Errorf("invalid approval mode %q", *mode),
		)
	}
	now := time.Now().UTC()
	if err := r.engine.deps.DB.UpdateRoomApprovalMode(ctx, r.id, mode, now); err != nil {
		return err
	}
	if mode != nil {
		v := *mode
		r.meta.ApprovalMode = &v
	} else {
		r.meta.ApprovalMode = nil
	}
	r.meta.UpdatedAt = now
	r.syncMetaSnapshot()
	return nil
}

func (r *Room) handleChangeActiveModel(ctx context.Context, modelRef string) error {
	trimmed := strings.TrimSpace(modelRef)
	if trimmed != "" {
		snap := r.engine.snapshot()
		if snap == nil || snap.Catalog == nil {
			return core.NewError(core.ErrNotFound, "尚未配置模型目录。", errors.New("catalog is nil"))
		}
		if _, err := snap.Catalog.ResolveRef(trimmed, ""); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	if err := r.engine.deps.DB.UpdateRoomModel(ctx, r.id, trimmed, now); err != nil {
		return err
	}
	r.meta.ActiveModel = trimmed
	r.meta.UpdatedAt = now
	r.syncMetaSnapshot()
	return nil
}

func (r *Room) handleDeliverJobSummary(_ context.Context, summary JobSummaryDelivery) error {
	line := strings.TrimSpace(summary.SummaryLine)
	if line == "" {
		return nil
	}
	runID := summary.RunID
	if runID == "" {
		runID = platform.NewRunID()
	}
	outcome := summary.Outcome
	if outcome == "" {
		outcome = core.OutcomeCompleted
	}
	now := time.Now().UTC()
	batch := []core.TranscriptRecord{
		{
			Kind:         core.RecordMessage,
			At:           now,
			RunID:        runID,
			Role:         core.RoleUser,
			Origin:       core.OriginJobSummary,
			ScheduleID:   summary.ScheduleID,
			ScheduleName: summary.ScheduleName,
			Blocks:       []core.ContentBlock{core.TextBlock(line)},
		},
		{
			Kind:      core.RecordRunEnd,
			At:        now,
			RunID:     runID,
			AgentID:   summary.AgentID,
			Outcome:   outcome,
			LatencyMS: summary.LatencyMS,
		},
	}
	written, err := r.log.AppendBatchAndSync(batch)
	if err != nil {
		return err
	}
	for _, rec := range written {
		if rec.Kind == core.RecordMessage {
			r.activeRecords = append(r.activeRecords, rec)
		}
	}
	r.touchActivity()
	return nil
}

func (r *Room) persistToLog(
	rec core.TranscriptRecord,
	syncDisk bool,
) (core.TranscriptRecord, error) {
	if syncDisk {
		return r.log.AppendAndSync(rec)
	}
	return r.log.Append(rec)
}

func (r *Room) closeLog() {
	if r.log == nil {
		return
	}
	if err := r.log.Close(); err != nil {
		slog.Warn("close room transcript log failed", "roomId", r.id, "error", err)
	}
	r.log = nil
}

func (r *Room) drainInbox() {
	closedErr := roomClosedError(r.id)
	for {
		select {
		case task := <-r.inbox:
			switch task.kind {
			case taskUserTurn:
				task.turnReply <- turnReplyMsg{err: closedErr}
			case taskHeartbeatTick:
				task.heartbeatReply <- heartbeatReplyMsg{err: closedErr}
			case taskCompactSegment:
				task.compactReply <- compactReplyMsg{err: closedErr}
			case taskResetSegment:
				task.resetReply <- resetReplyMsg{err: closedErr}
			case taskChangeWorkDir, taskChangeApprovalMode, taskChangeActiveModel, taskDeliverJobSummary:
				task.errReply <- closedErr
			}
		default:
			return
		}
	}
}

func (r *Room) setActiveCancel(cancel context.CancelCauseFunc) {
	r.ctrlMu.Lock()
	r.activeCancel = cancel
	r.ctrlMu.Unlock()
}

func (r *Room) clearActiveCancel() {
	r.ctrlMu.Lock()
	r.activeCancel = nil
	r.ctrlMu.Unlock()
}

func (r *Room) setStatus(st core.RoomStatus) {
	r.ctrlMu.Lock()
	r.status = st
	r.lastActive = time.Now().UTC()
	r.ctrlMu.Unlock()
}

func (r *Room) setIdle() {
	now := time.Now().UTC()
	r.ctrlMu.Lock()
	r.status = core.RoomStatus{
		RoomID:    r.id,
		Kind:      core.RoomIdle,
		UpdatedAt: now,
	}
	r.lastActive = now
	r.ctrlMu.Unlock()
}

func (r *Room) updatePendingStatus(agent core.AgentDefinition, pending *core.PendingApproval) {
	now := time.Now().UTC()
	r.ctrlMu.Lock()
	if pending != nil {
		copied := *pending
		r.status = core.RoomStatus{
			RoomID:    r.id,
			Kind:      core.RoomWaitingApproval,
			AgentID:   agent.ID,
			Speaker:   agent.Name,
			Pending:   &copied,
			UpdatedAt: now,
		}
	} else if r.status.Kind == core.RoomWaitingApproval {
		r.status.Kind = core.RoomRunning
		r.status.Pending = nil
		r.status.UpdatedAt = now
	}
	r.lastActive = now
	r.ctrlMu.Unlock()
}

func (r *Room) syncMetaSnapshot() {
	r.ctrlMu.Lock()
	r.metaSnapshot = cloneRoomMeta(r.meta)
	r.lastActive = time.Now().UTC()
	r.ctrlMu.Unlock()
}

func (r *Room) touchActivity() {
	now := time.Now().UTC()
	r.meta.UpdatedAt = now
	r.syncMetaSnapshot()
	if r.engine.deps.DB != nil {
		_ = r.engine.deps.DB.TouchRoom(context.Background(), r.id, now)
	}
}

func (r *Room) approvalConfig(snap *config.Snapshot) config.ApprovalConfig {
	if snap != nil {
		return snap.Approval
	}
	return config.ApprovalConfig{
		Mode:    core.ApprovalAsk,
		Timeout: 5 * time.Minute,
	}
}

func sealUnfinishedRun(
	roomLog *transcript.RoomLog,
	unfinished *transcript.UnfinishedRun,
) ([]core.TranscriptRecord, error) {
	now := time.Now().UTC()
	var batch []core.TranscriptRecord
	if len(unfinished.PendingToolCalls) > 0 {
		blocks := make([]core.ContentBlock, 0, len(unfinished.PendingToolCalls))
		for _, call := range unfinished.PendingToolCalls {
			blocks = append(blocks, core.ToolResultBlock(
				call.ToolCallID,
				call.ToolName,
				"Tool execution was interrupted by an unexpected restart.",
				false,
				"interrupted by restart",
				0,
				"",
			))
		}
		batch = append(batch, core.TranscriptRecord{
			Kind:    core.RecordMessage,
			At:      now,
			RunID:   unfinished.RunID,
			Role:    core.RoleTool,
			AgentID: unfinished.AgentID,
			Speaker: unfinished.Speaker,
			Blocks:  blocks,
		})
	}
	batch = append(batch, core.TranscriptRecord{
		Kind:    core.RecordRunEnd,
		At:      now,
		RunID:   unfinished.RunID,
		AgentID: unfinished.AgentID,
		Outcome: core.OutcomeInterrupted,
		ErrText: "interrupted by restart",
	})
	return roomLog.AppendBatchAndSync(batch)
}

func buildHeartbeatPrompt(
	now time.Time,
	records []core.TranscriptRecord,
	upcoming []core.Schedule,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Current local time: %s (%s)\n", now.Format("2006-01-02 15:04"), now.Weekday().String())

	if snippet := recentDialogueSnippet(records, heartbeatRecentLines); snippet != "" {
		b.WriteString("\nRecent conversation excerpt:\n")
		b.WriteString(snippet)
		b.WriteString("\n")
	}
	if len(upcoming) > 0 {
		loc := now.Location()
		var lines []string
		for _, item := range upcoming {
			if item.Enabled && !item.NextRunAt.IsZero() {
				when := item.NextRunAt.In(loc).Format("2006-01-02 15:04")
				lines = append(lines, fmt.Sprintf("- %s at %s", item.Name, when))
			}
		}
		if len(lines) > 0 {
			b.WriteString("\nUpcoming schedules:\n")
			b.WriteString(strings.Join(lines, "\n"))
			b.WriteString("\n")
		}
	}
	b.WriteString("\nDecide whether to send a brief, warm, genuinely relevant check-in message right now.")
	return b.String()
}

func recentDialogueSnippet(records []core.TranscriptRecord, maxLines int) string {
	var lines []string
	for _, rec := range records {
		if rec.Kind != core.RecordMessage {
			continue
		}
		if rec.Role != core.RoleUser && rec.Role != core.RoleAssistant {
			continue
		}
		var sb strings.Builder
		for _, blk := range rec.Blocks {
			if blk.Kind == core.BlockText {
				sb.WriteString(blk.Text)
			}
		}
		text := strings.TrimSpace(sb.String())
		if text == "" {
			continue
		}
		speaker := rec.Speaker
		if speaker == "" {
			speaker = string(rec.Role)
		}
		lines = append(lines, fmt.Sprintf("%s: %s", speaker, truncateRunes(text, 180)))
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func cloneRoomMeta(meta core.RoomMeta) core.RoomMeta {
	copied := meta
	if meta.ApprovalMode != nil {
		v := *meta.ApprovalMode
		copied.ApprovalMode = &v
	}
	if len(meta.Members) > 0 {
		copied.Members = slices.Clone(meta.Members)
	}
	return copied
}

func roomClosedError(roomID string) error {
	return core.NewError(
		core.ErrCancelled,
		"房间已关闭或正在回收，请重试。",
		fmt.Errorf("room %q is closed", roomID),
	)
}
