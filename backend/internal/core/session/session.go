// Package session 管理单次打开会话的四态准入、在途排空、审批发布、主子代理名册及历史读写。
package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/storage/history"
)

// Project 是会话读取所属项目身份、工作目录与共享启用状态的最小只读接口，避免反向依赖 project 包。
type Project interface {
	ID() string
	Path() string
	Active() bool
}

// Dependencies 提供构造冷开 Session 所需的只读配置、历史存储、事件出口与按实例注销回调。
type Dependencies struct {
	History             *history.Store
	PrimaryName         string
	DefaultApprovalMode core.ApprovalMode
	Emitter             func(core.Event)
	OnDeregister        func(*Session)
}

// ApprovalSnapshot 表示会话打开时的审批状态值快照，显式声明全部字段，不匿名嵌入事件载荷。
type ApprovalSnapshot struct {
	SessionID     string
	GlobalMode    core.ApprovalMode
	SessionMode   *core.ApprovalMode
	EffectiveMode core.ApprovalMode
}

// Snapshot 是冷开装载完成后的只读值快照，供 SDK 组合公开的 OpenedSession。
type Snapshot struct {
	Session   core.Session
	Primary   AgentSummary
	Subagents []AgentSummary
	History   HistoryPage
	Approval  ApprovalSnapshot
}

type lifecycleState uint8

const (
	stateOpening lifecycleState = iota + 1
	stateOpen
	stateClosing
	stateDeleting
	stateClosed
)

const (
	approvalInherit uint32 = iota
	approvalAsk
	approvalAuto
	approvalBypass
)

type lifecycleResult struct {
	done chan struct{}
	err  error
}

// LifecycleOp 表示一次会话关闭或删除操作句柄，用于 SDK 分离应用托管执行者与请求等待者。
// 仅 IsLeader() 为 true 的首个调用方负责在应用上下文中调用 Run（计入退出排空）；
// 其余同类等待者调用 Wait(reqCtx) 共享同一结果，调用方取消仅结束自身等待而不撤销后台执行。
type LifecycleOp struct {
	leader bool
	res    *lifecycleResult
	run    func(context.Context) error
	once   sync.Once
}

// IsLeader 返回当前调用方是否为本次关闭或删除的唯一执行者。
func (o *LifecycleOp) IsLeader() bool { return o.leader }

// Run 由唯一执行者在应用托管上下文中调用；完成资源释放与按实例注销后关闭完成信号并唤醒所有等待者。
func (o *LifecycleOp) Run(ctx context.Context) error {
	if !o.leader || o.run == nil {
		return o.Wait(ctx)
	}
	o.once.Do(func() {
		o.res.err = o.run(ctx)
		close(o.res.done)
	})
	return o.res.err
}

// Wait 在调用方上下文下等待本次操作彻底完成（含按实例注销）；ctx 取消只结束本次等待。
func (o *LifecycleOp) Wait(ctx context.Context) error {
	select {
	case <-o.res.done:
		return o.res.err
	default:
	}
	select {
	case <-o.res.done:
		return o.res.err
	case <-ctx.Done():
		return contextError(ctx)
	}
}

// Session 持有一次打开会话期间的生命周期状态、短操作排空计数、审批覆盖、主子名册与历史日志句柄。
// mu 仅保护内存状态切换与名册切片，严禁在持锁期间执行 I/O、停运回调、事件投递或等待。
type Session struct {
	id                  string
	project             Project
	history             *history.Store
	primaryName         string
	defaultApprovalMode core.ApprovalMode
	emit                func(core.Event)
	onDeregister        func(*Session)

	mu               sync.Mutex
	state            lifecycleState
	openDone         chan struct{}
	inFlight         int
	drainCh          chan struct{}
	updatingApproval bool
	op               *lifecycleResult
	closedRes        *lifecycleResult
	deletedRes       *lifecycleResult
	openCloseErr     error
	subagents        []*Agent

	// 以下字段在 Open 阶段单写发布（或由 Close 接管），进入 stateOpen 后保持只读。
	log          *history.SessionLog
	primary      *Agent
	approvalMode atomic.Uint32
}

// New 构造处于 opening 态的冷开会话实例；调用方须先向所属 Project 排他登记后再调用 Open。
func New(project Project, id string, deps Dependencies) *Session {
	if deps.Emitter == nil {
		deps.Emitter = func(core.Event) {}
	}
	return &Session{
		id:                  id,
		project:             project,
		history:             deps.History,
		primaryName:         cmp.Or(deps.PrimaryName, "Primary"),
		defaultApprovalMode: deps.DefaultApprovalMode,
		emit:                deps.Emitter,
		onDeregister:        deps.OnDeregister,
		state:               stateOpening,
		openDone:            make(chan struct{}),
	}
}

// NewDeleting 构造未打开会话的删除占位实例（无日志与 Agent），供 SDK 先登记再调用 StartDelete。
func NewDeleting(id string, onDeregister func(*Session)) *Session {
	return &Session{
		id:           id,
		onDeregister: onDeregister,
		state:        stateDeleting,
	}
}

// ID 返回会话标识。
func (s *Session) ID() string { return s.id }

// ProjectID 返回所属项目标识（删除占位实例无项目引用时返回空串）。
func (s *Session) ProjectID() string {
	if s.project == nil {
		return ""
	}
	return s.project.ID()
}

// ProjectPath 返回所属项目的规范化不可变目录（删除占位实例返回空串）。
func (s *Session) ProjectPath() string {
	if s.project == nil {
		return ""
	}
	return s.project.Path()
}

// ConflictReason 返回当前生命周期对应的结构化冲突原因码，供 Project.Register 拒绝重复登记。
func (s *Session) ConflictReason() string {
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	return conflictReasonForState(state)
}

// Open 在锁外执行冷加载与未闭合运行恢复；若期间无 Close 接管则发布为 open 并返回首屏快照。
// 若装载失败且无 Close 重叠，本方法释放已开日志后调用 OnDeregister 注销占位；
// 若装载期间已有 Close 接管，无论装载成败均由 Close 统一完成释放与注销，本方法不提前移除占位。
func (s *Session) Open(ctx context.Context, meta core.Session) (Snapshot, error) {
	mainID := platform.PrimaryAgentID(s.id)
	loaded, loadErr := s.history.OpenSession(ctx, s.id, mainID)
	var openCloseErr error
	if loadErr == nil {
		if recErr := recoverUnfinished(ctx, mainID, loaded); recErr != nil {
			openCloseErr = loaded.Log.Close(context.Background())
			loadErr = attachSecondaryError(recErr, "close session log", openCloseErr)
			loaded = nil
		}
	}

	if loadErr != nil {
		s.mu.Lock()
		if s.state == stateClosing {
			// 关闭方已接管：资源已释放，仅传递可能的关闭错误并唤醒关闭方，由关闭方统一注销占位。
			s.openCloseErr = openCloseErr
			close(s.openDone)
			s.mu.Unlock()
			return Snapshot{}, loadErr
		}
		deregRes := &lifecycleResult{done: make(chan struct{})}
		s.state = stateClosed
		s.closedRes = deregRes
		close(s.openDone)
		s.mu.Unlock()

		s.deregister()
		close(deregRes.done)
		return Snapshot{}, loadErr
	}

	var mainHeader core.HistoryHeader
	if loaded.MainHeader != nil {
		mainHeader = *loaded.MainHeader
	} else {
		// 空历史尚无身份头，首次写入业务事实时随首条记录合批落盘。
		mainHeader = core.NewHistoryHeader(
			core.AgentRolePrimary,
			s.primaryName,
			core.AgentDefinitionPrimary,
			"",
			meta.CreatedAt,
		)
	}
	primary := newAgent(
		mainID,
		mainHeader,
		len(loaded.MainFirstPage.Entries) > 0,
		loaded.MainLastOutcome,
		loaded.MainTotals,
	)
	subagents := make([]*Agent, len(loaded.Subagents))
	subagentSummaries := make([]AgentSummary, len(loaded.Subagents))
	for i, probe := range loaded.Subagents {
		agent := newAgent(probe.AgentID, probe.Header, probe.HasHistory, probe.LastOutcome, probe.Totals)
		subagents[i] = agent
		subagentSummaries[i] = agent.summary()
	}

	s.mu.Lock()
	if s.state == stateClosing {
		// 关闭方已抢先接管：移交已打开日志句柄给关闭方统一关闭并注销，不发布可用快照。
		s.log = loaded.Log
		close(s.openDone)
		s.mu.Unlock()
		return Snapshot{}, sessionConflictError("closing", fmt.Errorf("session %s is closing", s.id))
	}
	s.log = loaded.Log
	s.primary = primary
	s.subagents = subagents
	s.setApprovalMode(meta.ApprovalMode)
	s.state = stateOpen
	close(s.openDone)
	s.mu.Unlock()

	var sessionMode *core.ApprovalMode
	if meta.ApprovalMode != nil {
		sessionMode = new(*meta.ApprovalMode)
	}
	return Snapshot{
		Session:   meta,
		Primary:   primary.summary(),
		Subagents: subagentSummaries,
		History:   visiblePage(loaded.MainFirstPage),
		Approval: ApprovalSnapshot{
			SessionID:     s.id,
			GlobalMode:    s.defaultApprovalMode,
			SessionMode:   sessionMode,
			EffectiveMode: core.EffectiveApprovalMode(s.defaultApprovalMode, sessionMode),
		},
	}, nil
}

// Acquire 为 open 实例原子登记一次短操作准入；SDK 须在全部出口调用一次返回的 release 归还计数。
func (s *Session) Acquire() (func(), error) {
	s.mu.Lock()
	if s.state != stateOpen {
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return nil, err
	}
	s.inFlight++
	s.mu.Unlock()

	return sync.OnceFunc(func() {
		s.mu.Lock()
		s.inFlight--
		if s.inFlight == 0 && s.drainCh != nil {
			close(s.drainCh)
			s.drainCh = nil
		}
		s.mu.Unlock()
	}), nil
}

// BeginInputCommit 在状态锁内裁定本次用户输入进入写入与会话关门的先后；
// 若已关门则拒绝写入并返回 request.conflict。
func (s *Session) BeginInputCommit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != stateOpen {
		return s.stateConflictErrorLocked()
	}
	return nil
}

// StartClose 接纳一次关闭请求并返回操作句柄：
// - opening/open：成为唯一执行者（IsLeader == true），SDK 须在应用托管协程中执行 Run；
// - closing：返回共享结果的等待句柄（IsLeader == false）；
// - closed：返回等待注销完成的幂等句柄（IsLeader == false）；
// - deleting：返回 request.conflict。
func (s *Session) StartClose(stopRuns func(context.Context) error) (*LifecycleOp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch s.state {
	case stateOpening, stateOpen:
		wasOpen := s.state == stateOpen
		res := &lifecycleResult{done: make(chan struct{})}
		s.state = stateClosing
		s.op = res
		return &LifecycleOp{
			leader: true,
			res:    res,
			run: func(ctx context.Context) error {
				return s.executeClose(ctx, wasOpen, stopRuns, res)
			},
		}, nil

	case stateClosing:
		return &LifecycleOp{
			leader: false,
			res:    s.op,
		}, nil

	case stateClosed:
		res := s.closedRes
		if res == nil {
			res = &lifecycleResult{done: closedChan}
		}
		return &LifecycleOp{
			leader: false,
			res:    res,
		}, nil

	default:
		return nil, s.stateConflictErrorLocked()
	}
}

// Close 同步执行或等待会话关闭完成（供应用退出等同步关闭路径直接调用）。
func (s *Session) Close(ctx context.Context, stopRuns func(context.Context) error) error {
	op, err := s.StartClose(stopRuns)
	if err != nil {
		return err
	}
	if op.IsLeader() {
		return op.Run(ctx)
	}
	return op.Wait(ctx)
}

// StartDelete 接纳一次删除请求并返回操作句柄：
// - open：成为唯一执行者，依次排空短操作、停运、关日志并执行 remove；
// - NewDeleting 尚未启动的删除占位：成为唯一执行者，直接执行 remove；
// - 已运行中的 deleting（或刚完成删除的 closed）：返回共享结果的等待句柄（IsLeader == false）；
// - opening/closing/非删除进入的 closed：返回 request.conflict。
func (s *Session) StartDelete(
	stopRuns func(context.Context) error,
	remove func(context.Context) error,
) (*LifecycleOp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch s.state {
	case stateOpen:
		res := &lifecycleResult{done: make(chan struct{})}
		s.state = stateDeleting
		s.op = res
		return &LifecycleOp{
			leader: true,
			res:    res,
			run: func(ctx context.Context) error {
				return s.executeDelete(ctx, true, stopRuns, remove, res)
			},
		}, nil

	case stateDeleting:
		if s.op == nil {
			res := &lifecycleResult{done: make(chan struct{})}
			s.op = res
			return &LifecycleOp{
				leader: true,
				res:    res,
				run: func(ctx context.Context) error {
					return s.executeDelete(ctx, false, nil, remove, res)
				},
			}, nil
		}
		return &LifecycleOp{
			leader: false,
			res:    s.op,
		}, nil

	case stateClosed:
		if s.deletedRes != nil {
			return &LifecycleOp{
				leader: false,
				res:    s.deletedRes,
			}, nil
		}
		return nil, s.stateConflictErrorLocked()

	default:
		return nil, s.stateConflictErrorLocked()
	}
}

// Delete 同步执行或等待会话删除完成。
func (s *Session) Delete(
	ctx context.Context,
	stopRuns func(context.Context) error,
	remove func(context.Context) error,
) error {
	op, err := s.StartDelete(stopRuns, remove)
	if err != nil {
		return err
	}
	if op.IsLeader() {
		return op.Run(ctx)
	}
	return op.Wait(ctx)
}

func (s *Session) executeClose(
	ctx context.Context,
	wasOpen bool,
	stopRuns func(context.Context) error,
	res *lifecycleResult,
) error {
	if !wasOpen {
		<-s.openDone
	} else {
		s.waitDrained()
		if stopRuns != nil {
			if err := stopRuns(ctx); err != nil {
				// 停运未确认，Run 仍可能写入日志，恢复为 open 态供后续重试，不注销实例。
				s.mu.Lock()
				s.state = stateOpen
				s.op = nil
				s.mu.Unlock()
				return err
			}
		}
	}

	s.mu.Lock()
	log := s.log
	closeErr := s.openCloseErr
	s.mu.Unlock()

	if log != nil {
		closeErr = log.Close(ctx)
	}

	// 保持 closing 态直至按实例身份注销完成，确保并发关闭共享同一结果且注销先于完成通知。
	s.deregister()

	s.mu.Lock()
	s.state = stateClosed
	s.op = nil
	s.closedRes = res
	s.mu.Unlock()
	return closeErr
}

func (s *Session) executeDelete(
	ctx context.Context,
	wasOpen bool,
	stopRuns func(context.Context) error,
	remove func(context.Context) error,
	res *lifecycleResult,
) error {
	if wasOpen {
		s.waitDrained()
		if stopRuns != nil {
			if err := stopRuns(ctx); err != nil {
				// 停运未确认且资源仍有效：恢复为 open 并中止删除，不注销实例。
				s.mu.Lock()
				s.state = stateOpen
				s.op = nil
				s.mu.Unlock()
				return err
			}
		}

		s.mu.Lock()
		log := s.log
		s.mu.Unlock()

		if log != nil {
			if closeErr := log.Close(ctx); closeErr != nil {
				// 日志关闭失败：句柄不可复用，注销实例但不执行持久化数据删除。
				s.deregister()
				s.mu.Lock()
				s.state = stateClosed
				s.op = nil
				s.deletedRes = res
				s.mu.Unlock()
				return closeErr
			}
		}
	}

	var removeErr error
	if remove != nil {
		removeErr = remove(ctx)
	}

	// 保持 deleting 态直至注销完成，确保并发删除共享同一结果且注销先于完成通知。
	s.deregister()

	s.mu.Lock()
	s.state = stateClosed
	s.op = nil
	s.deletedRes = res
	s.mu.Unlock()
	return removeErr
}

func (s *Session) waitDrained() {
	s.mu.Lock()
	if s.inFlight == 0 {
		s.mu.Unlock()
		return
	}
	ch := s.drainCh
	if ch == nil {
		ch = make(chan struct{})
		s.drainCh = ch
	}
	s.mu.Unlock()
	<-ch
}

func (s *Session) deregister() {
	if s.onDeregister != nil {
		s.onDeregister(s)
	}
}

// Primary 返回主代理实体。
func (s *Session) Primary() *Agent { return s.primary }

// Subagents 在短锁内复制子代理名册指针切片供调用方在锁外安全遍历。
func (s *Session) Subagents() []*Agent {
	s.mu.Lock()
	list := slices.Clone(s.subagents)
	s.mu.Unlock()
	return list
}

// RegisterSubagent 先同步落盘子代理首条委派指令（作为子运行开始分界），再将子代理原子登记进名册，
// 避免首写失败残留幽灵子代理；首条指令不重复发射 history_appended，由调用方随 subagent_started 发布。
func (s *Session) RegisterSubagent(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	directive core.HistoryEntry,
) (*Agent, core.HistoryEntry, error) {
	s.mu.Lock()
	if s.state != stateOpen {
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return nil, core.HistoryEntry{}, err
	}
	s.mu.Unlock()

	offset, err := s.log.AppendAndSync(ctx, agentID, header, directive)
	if err != nil {
		return nil, core.HistoryEntry{}, err
	}
	directive.Offset = offset
	agent := newAgent(agentID, header, true, "", core.AgentTotals{})

	s.mu.Lock()
	s.subagents = append(s.subagents, agent)
	s.mu.Unlock()
	return agent, directive, nil
}

func (s *Session) rosterMember(agentID string) (isPrimary bool, found bool) {
	if s.primary != nil && s.primary.ID() == agentID {
		return true, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, agent := range s.subagents {
		if agent.ID() == agentID {
			return false, true
		}
	}
	return false, false
}

// ApprovalMode 无锁读取当前生效审批模式；会话未设置覆盖时继承全局默认模式。
func (s *Session) ApprovalMode() core.ApprovalMode {
	switch s.approvalMode.Load() {
	case approvalAsk:
		return core.ApprovalAsk
	case approvalAuto:
		return core.ApprovalAuto
	case approvalBypass:
		return core.ApprovalBypass
	default:
		return s.defaultApprovalMode
	}
}

// SetApprovalMode 串行化单会话审批更新：先在锁外持久化 SQLite，成功后再原子发布内存值并推送事件；
// 并发写竞争返回 request.conflict，持久化失败不改内存、不发事件。
// 调用方（SDK）须已持有 Acquire 短操作资格并确认所属项目处于 active 状态。
func (s *Session) SetApprovalMode(
	ctx context.Context,
	mode *core.ApprovalMode,
	save func(context.Context) error,
) error {
	s.mu.Lock()
	if s.state != stateOpen {
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return err
	}
	if s.updatingApproval {
		s.mu.Unlock()
		return sessionConflictError(
			"approval_updating",
			fmt.Errorf("session %s approval mode update in progress", s.id),
		)
	}
	s.updatingApproval = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.updatingApproval = false
		s.mu.Unlock()
	}()

	if err := save(ctx); err != nil {
		return err
	}
	s.setApprovalMode(mode)

	var sessionMode *core.ApprovalMode
	if mode != nil {
		sessionMode = new(*mode)
	}
	s.emit(core.Event{
		Source: core.EventSource{
			ProjectID: s.ProjectID(),
			SessionID: s.id,
		},
		Payload: core.SessionApprovalUpdated{
			GlobalMode:    s.defaultApprovalMode,
			SessionMode:   sessionMode,
			EffectiveMode: core.EffectiveApprovalMode(s.defaultApprovalMode, sessionMode),
		},
	})
	return nil
}

func (s *Session) setApprovalMode(mode *core.ApprovalMode) {
	if mode == nil {
		s.approvalMode.Store(approvalInherit)
		return
	}
	switch *mode {
	case core.ApprovalAsk:
		s.approvalMode.Store(approvalAsk)
	case core.ApprovalAuto:
		s.approvalMode.Store(approvalAuto)
	case core.ApprovalBypass:
		s.approvalMode.Store(approvalBypass)
	}
}

func (s *Session) stateConflictErrorLocked() *core.Error {
	reason := conflictReasonForState(s.state)
	return sessionConflictError(reason, fmt.Errorf("session %s is %s", s.id, reason))
}

func conflictReasonForState(state lifecycleState) string {
	switch state {
	case stateOpening:
		return "opening"
	case stateOpen:
		return "already_open"
	case stateClosing:
		return "closing"
	case stateDeleting:
		return "deleting"
	default:
		return "not_open"
	}
}

func sessionConflictError(reason string, cause error) *core.Error {
	return core.NewError(
		core.ErrConflict,
		map[string]any{
			core.ErrParamResource: "session",
			core.ErrParamReason:   reason,
		},
		cause,
	)
}

func contextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrRequestTimeout, nil, err)
	}
	return core.NewError(core.ErrRequestCanceled, nil, err)
}

func attachSecondaryError(primary error, action string, secondary error) error {
	if secondary == nil {
		return primary
	}
	if primary != nil {
		return fmt.Errorf("%w (%s failed: %v)", primary, action, secondary)
	}
	return secondary
}

var closedChan = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()
