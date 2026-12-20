// Package engine 提供基于单协程房间 Actor 的核心运行时、多智能体群聊话权调度、ReAct 循环与隔离定时任务执行器。
package engine

import (
	"context"
	"encoding/json"
	"errors"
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
	"praxis/internal/storage/sqlite"
	"praxis/internal/storage/transcript"
	"praxis/internal/toolcore"
	"praxis/internal/toolexec"
)

const (
	defaultIdleRoomTTL  = 15 * time.Minute
	idleReaperInterval  = time.Minute
	defaultRoomInboxCap = 32
)

// StreamChunkKind 标识模型流式响应期间的增量片段类型。
type StreamChunkKind string

const (
	ChunkText     StreamChunkKind = "text"
	ChunkThinking StreamChunkKind = "thinking"
)

// StreamChunk 描述单次模型流式输出中的增量文本或思考片段。
type StreamChunk struct {
	Kind StreamChunkKind
	Text string
}

// ModelRequest 是引擎向模型调用层提交的协议中立推理请求，避免引擎耦合具体上游 SDK。
type ModelRequest struct {
	Model          core.ModelSpec
	SystemPrompt   string
	Messages       []core.TranscriptRecord
	Tools          []core.ToolDefinition
	PromptCacheKey string
	JSONSchema     json.RawMessage
}

// ModelResponse 封装单次模型调用（含内部重试）的完整块序列、停止原因、推理状态与耗时统计。
type ModelResponse struct {
	Blocks         []core.ContentBlock
	Text           string
	StopReason     string
	ReasoningState *core.ReasoningState
	Usage          core.Usage
	Timings        core.Timings
	Attempts       int
}

// ModelCaller 是引擎消费的最小模型推理接口（由 bootstrap 适配 modelcall.Client 注入）。
type ModelCaller interface {
	Complete(ctx context.Context, req ModelRequest) (ModelResponse, error)
	Stream(ctx context.Context, req ModelRequest, onChunk func(StreamChunk)) (ModelResponse, error)
}

// PromptBuildRequest 描述为指定房间与智能体组装系统提示词及技能能力所需的上下文。
type PromptBuildRequest struct {
	RoomID     string
	RoomAlias  string
	RoomKind   core.RoomKind
	WorkDir    string
	Agent      core.AgentDefinition
	ExtraNote  string
	RoomRoster []core.AgentDefinition
}

// BuiltPrompt 承载组装完成的静态系统提示词、附加工具（如 load_skill）与允许读取的技能目录。
type BuiltPrompt struct {
	SystemPrompt     string
	ExtraTools       []toolcore.Tool
	AllowedSkillDirs []string
}

// AgentPromptBuilder 负责按房间与智能体维度组装系统提示词、绑定技能工具与目录权限。
type AgentPromptBuilder interface {
	BuildPrompt(ctx context.Context, req PromptBuildRequest) (BuiltPrompt, error)
}

// Dependencies 定义引擎构造期注入的共享依赖集合；构造后只读复用。
type Dependencies struct {
	Config        *config.Holder
	DB            *sqlite.Database
	Transcripts   *transcript.Store
	Tools         *toolcore.Registry
	Model         ModelCaller
	Approval      *approval.Gate
	Executor      *toolexec.Executor
	Compressor    *modelctx.Compressor
	PromptBuilder AgentPromptBuilder
}

// Engine 维护活跃房间 Actor 注册表与共享基础设施，负责 c2c-main 常驻、群聊懒加载/空闲回收及优雅停机。
type Engine struct {
	deps        Dependencies
	reaperStop  chan struct{}
	reaperDone  chan struct{}
	shutdownCtx context.Context
	shutdownFn  context.CancelFunc

	mu      sync.Mutex
	rooms   map[string]*Room
	opening map[string]chan struct{}
	closed  bool
}

// NewEngine 构造核心运行时引擎并启动后台群聊空闲回收协程。
func NewEngine(deps Dependencies) *Engine {
	if deps.Tools == nil {
		deps.Tools = toolcore.NewRegistry(nil)
	}
	if deps.Approval == nil {
		deps.Approval = approval.NewGate()
	}
	if deps.Executor == nil {
		var spill *toolcore.OutputSpill
		if deps.Config != nil {
			if snap := deps.Config.Get(); snap != nil && snap.Root.ToolOutputDir != "" {
				spill = toolcore.NewOutputSpill(snap.Root.ToolOutputDir)
			}
		}
		deps.Executor = toolexec.NewExecutor(spill)
	}
	if deps.Compressor == nil {
		deps.Compressor = modelctx.NewCompressor(nil)
	}

	rootCtx, cancel := context.WithCancel(context.Background())
	eng := &Engine{
		deps:        deps,
		reaperStop:  make(chan struct{}),
		reaperDone:  make(chan struct{}),
		shutdownCtx: rootCtx,
		shutdownFn:  cancel,
		rooms:       make(map[string]*Room),
		opening:     make(map[string]chan struct{}),
	}
	go eng.runIdleReaper()
	return eng
}

// EnsureC2CRoom 确保主伴侣房间 c2c-main 在 SQLite 中存在并预热启动其常驻 Actor。
func (e *Engine) EnsureC2CRoom(ctx context.Context) (core.RoomMeta, error) {
	meta, err := e.deps.DB.GetRoom(ctx, core.DefaultC2CRoomID)
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			return core.RoomMeta{}, err
		}
		snap := e.snapshot()
		workDir := ""
		if snap != nil {
			workDir = snap.WorkDir
		}
		now := time.Now().UTC()
		meta = core.RoomMeta{
			ID:            core.DefaultC2CRoomID,
			Alias:         "main",
			Kind:          core.RoomC2C,
			WorkDir:       workDir,
			ActiveSegment: 1,
			Members:       []string{core.AgentPrimaryID},
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if createErr := e.deps.DB.CreateRoom(ctx, meta); createErr != nil {
			// 并发首次初始化兜底重查一次。
			existing, getErr := e.deps.DB.GetRoom(ctx, core.DefaultC2CRoomID)
			if getErr != nil {
				return core.RoomMeta{}, createErr
			}
			meta = existing
		}
	}
	room, err := e.openRoom(ctx, meta.ID)
	if err != nil {
		return core.RoomMeta{}, err
	}
	return room.Meta(), nil
}

// CreateGroupRoom 在 SQLite 中创建以全部已配置智能体为成员、以全局工作目录为初始目录的新群聊房间。
func (e *Engine) CreateGroupRoom(ctx context.Context, alias string) (core.RoomMeta, error) {
	snap := e.snapshot()
	workDir := ""
	if snap != nil {
		workDir = snap.WorkDir
	}
	resolvedMembers := defaultGroupMemberIDs(snapshotAgents(snap))
	now := time.Now().UTC()
	meta := core.RoomMeta{
		ID:            platform.NewRoomID(),
		Alias:         strings.TrimSpace(alias),
		Kind:          core.RoomGroup,
		WorkDir:       workDir,
		ActiveSegment: 1,
		Members:       resolvedMembers,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := e.deps.DB.CreateRoom(ctx, meta); err != nil {
		return core.RoomMeta{}, err
	}
	return meta, nil
}

// openRoom 获取已活跃房间 Actor，或按需从 SQLite 与 JSONL 懒加载并启动单协程 Actor。
func (e *Engine) openRoom(ctx context.Context, roomID string) (*Room, error) {
	id := strings.TrimSpace(roomID)
	if id == "" {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"房间标识不能为空。",
			errors.New("room id is required"),
		)
	}

	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return nil, engineShuttingDownError()
		}
		if existing, ok := e.rooms[id]; ok {
			if !existing.isClosing() {
				e.mu.Unlock()
				return existing, nil
			}
			done := existing.done
			e.mu.Unlock()
			// 等待同 ID 正在回收关闭的旧 Actor 彻底释放文件句柄后再重开。
			select {
			case <-done:
				continue
			case <-e.shutdownCtx.Done():
				return nil, engineShuttingDownError()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if waitCh, ok := e.opening[id]; ok {
			e.mu.Unlock()
			// 等待同 ID 在途的懒加载完成，避免并发重复打开同一房间日志。
			select {
			case <-waitCh:
				continue
			case <-e.shutdownCtx.Done():
				return nil, engineShuttingDownError()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			e.mu.Unlock()
			return nil, err
		}

		waitCh := make(chan struct{})
		e.opening[id] = waitCh
		e.mu.Unlock()

		return e.openAndRegisterRoom(ctx, id, waitCh)
	}
}

func (e *Engine) openAndRegisterRoom(
	ctx context.Context,
	id string,
	waitCh chan struct{},
) (*Room, error) {
	completed := false
	defer func() {
		if !completed {
			e.releaseOpening(id, waitCh)
		}
	}()

	openCtx, cancelOpen := context.WithCancel(ctx)
	stopShutdownWatch := context.AfterFunc(e.shutdownCtx, cancelOpen)
	meta, err := e.deps.DB.GetRoom(openCtx, id)
	stopShutdownWatch()
	cancelOpen()
	if err != nil {
		if e.shutdownCtx.Err() != nil {
			return nil, engineShuttingDownError()
		}
		return nil, err
	}
	if e.shutdownCtx.Err() != nil {
		return nil, engineShuttingDownError()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	roomLog, activeRecords, err := e.openRoomTranscript(meta)
	if err != nil {
		return nil, err
	}

	e.mu.Lock()
	if e.closed || ctx.Err() != nil {
		closed := e.closed
		e.mu.Unlock()
		// 停机或调用取消竞态下先在锁外关闭文件句柄，再由 defer 释放 opening 屏障。
		if closeErr := roomLog.Close(); closeErr != nil {
			slog.Warn(
				"close room transcript log after aborted open failed",
				"roomId", id,
				"error", closeErr,
			)
		}
		if closed {
			return nil, engineShuttingDownError()
		}
		return nil, ctx.Err()
	}

	room := e.newRoom(meta, roomLog, activeRecords)
	e.rooms[id] = room
	delete(e.opening, id)
	completed = true
	e.mu.Unlock()

	go room.run()
	close(waitCh)
	return room, nil
}

func (e *Engine) releaseOpening(id string, waitCh chan struct{}) {
	e.mu.Lock()
	if cur, ok := e.opening[id]; ok && cur == waitCh {
		delete(e.opening, id)
	}
	e.mu.Unlock()
	close(waitCh)
}

func engineShuttingDownError() error {
	return core.NewError(
		core.ErrCancelled,
		"运行时正在关闭，无法打开房间。",
		errors.New("engine is shutting down"),
	)
}

// Room 查找当前内存中的活跃房间 Actor（不触发懒加载）。
func (e *Engine) Room(roomID string) (*Room, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	room, ok := e.rooms[roomID]
	if !ok || room.isClosing() {
		return nil, false
	}
	return room, true
}

// SubmitUserTurn 向目标房间投递一条人类消息并等待该轮（含群聊内部接力）完成。
func (e *Engine) SubmitUserTurn(
	ctx context.Context,
	roomID string,
	turn UserTurn,
) (TurnOutcome, error) {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return TurnOutcome{}, err
	}
	return room.submitUserTurn(ctx, turn)
}

// SubmitHeartbeat 向 c2c-main 投递一次主动关怀心跳检查（同邮箱串行消除 TOCTOU）。
func (e *Engine) SubmitHeartbeat(
	ctx context.Context,
	tick HeartbeatTick,
) (HeartbeatOutcome, error) {
	room, err := e.openRoom(ctx, core.DefaultC2CRoomID)
	if err != nil {
		return HeartbeatOutcome{}, err
	}
	return room.submitHeartbeat(ctx, tick)
}

// CompactRoom 在目标房间邮箱中串行执行手动 /compact 上下文压缩。
func (e *Engine) CompactRoom(
	ctx context.Context,
	roomID string,
	focus string,
) (CompactOutcome, error) {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return CompactOutcome{}, err
	}
	return room.compactSegment(ctx, focus)
}

// ResetRoomSegment 在目标房间邮箱中串行执行 /new 切换至新分段文件并关闭旧句柄。
func (e *Engine) ResetRoomSegment(ctx context.Context, roomID string) (int, error) {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return 0, err
	}
	return room.resetSegment(ctx)
}

// ChangeRoomWorkDir 在目标房间邮箱中串行校验并切换工作目录，杜绝运行中目录分裂。
func (e *Engine) ChangeRoomWorkDir(ctx context.Context, roomID, workDir string) error {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return err
	}
	return room.changeWorkDir(ctx, workDir)
}

// ChangeRoomApprovalMode 在目标房间邮箱中串行切换审批模式覆盖（nil 恢复全局配置）。
func (e *Engine) ChangeRoomApprovalMode(
	ctx context.Context,
	roomID string,
	mode *core.ApprovalMode,
) error {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return err
	}
	return room.changeApprovalMode(ctx, mode)
}

// ChangeRoomModel 在目标房间邮箱中串行切换生效模型（空串恢复默认模型）。
func (e *Engine) ChangeRoomModel(ctx context.Context, roomID, modelRef string) error {
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return err
	}
	return room.changeActiveModel(ctx, modelRef)
}

// deliverJobSummary 向目标房间投递一条精简的定时任务完成摘要记录。
func (e *Engine) deliverJobSummary(
	ctx context.Context,
	roomID string,
	summary JobSummaryDelivery,
) error {
	if strings.TrimSpace(roomID) == "" {
		roomID = core.DefaultC2CRoomID
	}
	room, err := e.openRoom(ctx, roomID)
	if err != nil {
		return err
	}
	return room.deliverJobSummary(ctx, summary)
}

// CancelRoom 无阻塞取消指定房间正在运行的任务并清空群聊排队的后续智能体接力。
func (e *Engine) CancelRoom(roomID string) bool {
	room, ok := e.Room(roomID)
	if !ok {
		return false
	}
	return room.cancelActive()
}

// ResolveApproval 向审批门控提交主人的人工放行/拒绝裁决（仅受理已送达审批项）。
func (e *Engine) ResolveApproval(decision approval.Decision) error {
	return e.deps.Approval.Resolve(decision)
}

// MarkApprovalDelivered 通知审批门控指定审批提示已送达渠道，放开 Resolve 屏障。
func (e *Engine) MarkApprovalDelivered(roomID, agentID, callID string) bool {
	return e.deps.Approval.MarkPromptDelivered(roomID, agentID, callID)
}

// RoomStatus 返回指定房间的无阻塞即时运行状态快照。
func (e *Engine) RoomStatus(roomID string) core.RoomStatus {
	room, ok := e.Room(roomID)
	if !ok {
		return core.RoomStatus{
			RoomID: roomID,
			Kind:   core.RoomIdle,
		}
	}
	return room.statusSnapshot()
}

// evictIdleRooms 回收超过空闲阈值的非 c2c-main 活跃群聊房间，释放文件句柄与协程。
func (e *Engine) evictIdleRooms(ctx context.Context) {
	now := time.Now().UTC()
	var victims []*Room

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	for id, room := range e.rooms {
		if id == core.DefaultC2CRoomID {
			continue
		}
		if room.tryMarkIdleClosing(now, defaultIdleRoomTTL) {
			victims = append(victims, room)
		}
	}
	e.mu.Unlock()

	for _, victim := range victims {
		victim.requestClose()
		select {
		case <-victim.done:
		case <-ctx.Done():
			return
		}
		e.removeClosedRoom(victim)
		slog.Info("evicted idle group room", "roomId", victim.id)
	}
}

// Shutdown 停止空闲回收、取消全部在途任务、关闭所有房间 Actor 并严格遵守 ctx 截止时间排空退出。
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	active := make([]*Room, 0, len(e.rooms))
	for _, room := range e.rooms {
		room.markClosing()
		active = append(active, room)
	}
	inFlight := make([]chan struct{}, 0, len(e.opening))
	for _, waitCh := range e.opening {
		inFlight = append(inFlight, waitCh)
	}
	e.mu.Unlock()

	close(e.reaperStop)
	e.shutdownFn()

	for _, room := range active {
		room.cancelActive()
		room.requestClose()
	}

	allDone := make(chan struct{})
	go func() {
		<-e.reaperDone
		for _, waitCh := range inFlight {
			<-waitCh
		}
		for _, room := range active {
			<-room.done
		}
		close(allDone)
	}()

	select {
	case <-allDone:
		e.mu.Lock()
		clear(e.rooms)
		e.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) runIdleReaper() {
	defer close(e.reaperDone)
	ticker := time.NewTicker(idleReaperInterval)
	defer ticker.Stop()

	for {
		select {
		case <-e.reaperStop:
			return
		case <-ticker.C:
			e.evictIdleRooms(e.shutdownCtx)
		}
	}
}

func (e *Engine) removeClosedRoom(target *Room) {
	e.mu.Lock()
	if cur, ok := e.rooms[target.id]; ok && cur == target {
		delete(e.rooms, target.id)
	}
	e.mu.Unlock()
}

func (e *Engine) snapshot() *config.Snapshot {
	if e.deps.Config == nil {
		return nil
	}
	return e.deps.Config.Get()
}

func (e *Engine) buildPrompt(ctx context.Context, req PromptBuildRequest) (BuiltPrompt, error) {
	if e.deps.PromptBuilder != nil {
		return e.deps.PromptBuilder.BuildPrompt(ctx, req)
	}
	sys := strings.TrimSpace(req.Agent.Instructions)
	if note := strings.TrimSpace(req.ExtraNote); note != "" {
		if sys != "" {
			sys += "\n\n"
		}
		sys += note
	}
	return BuiltPrompt{SystemPrompt: sys}, nil
}

// snapshotAgents 返回快照中的智能体集合；快照未就绪时返回空集合。
func snapshotAgents(snap *config.Snapshot) core.AgentDefinitions {
	if snap == nil {
		return core.AgentDefinitions{}
	}
	return snap.Agents
}

// snapshotCatalog 返回快照中的模型目录；快照未就绪时返回 nil。
func snapshotCatalog(snap *config.Snapshot) *core.ModelCatalog {
	if snap == nil {
		return nil
	}
	return snap.Catalog
}

// speakerName 返回智能体展示名，缺省时回退为智能体标识。
func speakerName(name, agentID string) string {
	if name == "" {
		return agentID
	}
	return name
}

// resolveModel 按房间模型覆盖优先、其次智能体默认模型与推理档位的顺序解析生效模型。
func resolveModel(
	catalog *core.ModelCatalog,
	roomModel string,
	agentModel string,
	reasoningLevel string,
) (core.ModelSpec, error) {
	if catalog == nil {
		return core.ModelSpec{}, core.NewError(
			core.ErrNotFound,
			"尚未配置可用模型目录。",
			errors.New("model catalog is not configured"),
		)
	}
	if ref := strings.TrimSpace(roomModel); ref != "" {
		return catalog.ResolveRef(ref, "")
	}
	return catalog.ResolveRef(agentModel, reasoningLevel)
}

// defaultGroupMemberIDs 返回新建群聊的默认成员：全部已配置智能体，未配置时回退为主伴侣。
func defaultGroupMemberIDs(agents core.AgentDefinitions) []string {
	all := agents.All()
	if len(all) == 0 {
		return []string{core.AgentPrimaryID}
	}
	out := make([]string, 0, len(all))
	for _, def := range all {
		out = append(out, def.ID)
	}
	return out
}

func resolveRoomMembers(agents core.AgentDefinitions, memberIDs []string) []core.AgentDefinition {
	if agents.Len() == 0 {
		return []core.AgentDefinition{{
			ID:   core.AgentPrimaryID,
			Name: core.AgentPrimaryID,
		}}
	}
	members := make([]core.AgentDefinition, 0, len(memberIDs))
	seen := make(map[string]struct{}, len(memberIDs))
	for _, id := range memberIDs {
		def, ok := agents.Get(id)
		if !ok {
			continue
		}
		if _, dup := seen[def.ID]; dup {
			continue
		}
		seen[def.ID] = struct{}{}
		members = append(members, def)
	}
	if len(members) == 0 {
		primary := agents.Primary()
		if primary.ID != "" {
			return []core.AgentDefinition{primary}
		}
		all := agents.All()
		if len(all) > 0 {
			return slices.Clone(all[:1])
		}
	}
	return members
}
