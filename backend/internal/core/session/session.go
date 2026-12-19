// Package session 管理单次打开会话的四态准入、在途排空、审批发布、主代理状态及历史读写。
package session

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/storage/history"
)

// Dependencies 提供构造冷开 Session 所需的只读配置（PrimaryName 由调用方保证非空）与历史存储。
type Dependencies struct {
	History             *history.Store
	PrimaryName         string
	DefaultApprovalMode core.ApprovalMode
}

type lifecycleState uint8

const (
	stateOpening lifecycleState = iota + 1
	stateOpen
	stateClosing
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

// Session 持有一次打开会话期间的生命周期状态、短操作排空计数、审批覆盖、主代理与历史日志句柄。
// mu 仅保护内存状态切换，严禁在持锁期间执行 I/O、事件投递或等待。
type Session struct {
	id                  string
	history             *history.Store
	primaryName         string
	defaultApprovalMode core.ApprovalMode

	mu               sync.Mutex
	state            lifecycleState
	workDir          string
	openDone         chan struct{}
	inFlight         int
	drainCh          chan struct{}
	updatingApproval bool
	op               *lifecycleResult
	closedRes        *lifecycleResult
	openCloseErr     error

	// 以下字段在 Open 阶段单写发布（或由 Close 接管），进入 stateOpen 后保持只读。
	log          *history.SessionLog
	primary      *Agent
	approvalMode atomic.Uint32
}

// New 构造处于 opening 态的冷开会话实例。
func New(id, workDir string, deps Dependencies) *Session {
	return &Session{
		id:                  id,
		workDir:             workDir,
		history:             deps.History,
		primaryName:         deps.PrimaryName,
		defaultApprovalMode: deps.DefaultApprovalMode,
		state:               stateOpening,
		openDone:            make(chan struct{}),
	}
}

// ID 返回会话标识。
func (s *Session) ID() string { return s.id }

// WorkDir 返回会话当前生效的工作目录。
func (s *Session) WorkDir() string {
	s.mu.Lock()
	dir := s.workDir
	s.mu.Unlock()
	return dir
}

// SetWorkDir 先在锁外持久化新目录，成功后原子切换内存工作目录。
func (s *Session) SetWorkDir(ctx context.Context, dir string, save func(context.Context) error) error {
	s.mu.Lock()
	if s.state != stateOpen {
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	if err := save(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	if s.state == stateOpen {
		s.workDir = dir
	}
	s.mu.Unlock()
	return nil
}

// Open 在锁外执行冷加载与未闭合运行恢复；若期间无 Close 接管则发布为 open。
// 若装载失败且无 Close 重叠，本方法释放已开日志并转入 closed；
// 若装载期间已有 Close 接管，无论装载成败均由 Close 统一完成释放。
func (s *Session) Open(ctx context.Context, meta core.Session) error {
	mainID := platform.PrimaryAgentID(s.id)
	loaded, err := s.history.OpenSession(ctx, s.id, mainID)
	if err != nil {
		s.abortOpen(nil)
		return err
	}
	if err := recoverUnfinished(ctx, mainID, loaded); err != nil {
		closeErr := loaded.Log.Close(context.Background())
		s.abortOpen(closeErr)
		if closeErr != nil {
			return fmt.Errorf("%w (close session log failed: %v)", err, closeErr)
		}
		return err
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

	s.mu.Lock()
	if s.state == stateClosing {
		// 关闭方已抢先接管：移交已打开日志句柄给关闭方统一关闭，不发布为可用态。
		s.log = loaded.Log
		close(s.openDone)
		s.mu.Unlock()
		return sessionConflictError("closing", fmt.Errorf("session %s is closing", s.id))
	}
	s.log = loaded.Log
	s.primary = primary
	s.setApprovalMode(meta.ApprovalMode)
	s.state = stateOpen
	close(s.openDone)
	s.mu.Unlock()
	return nil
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

// Close 同步执行或等待会话关闭完成；并发或重复关闭共享同一关闭结果。
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	switch s.state {
	case stateOpening, stateOpen:
		wasOpen := s.state == stateOpen
		res := &lifecycleResult{done: make(chan struct{})}
		s.state = stateClosing
		s.op = res
		s.mu.Unlock()

		res.err = s.executeClose(ctx, wasOpen, res)
		close(res.done)
		return res.err

	case stateClosing:
		res := s.op
		s.mu.Unlock()
		return waitLifecycleResult(ctx, res)

	case stateClosed:
		res := s.closedRes
		s.mu.Unlock()
		if res == nil {
			return nil
		}
		return waitLifecycleResult(ctx, res)

	default:
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return err
	}
}

func (s *Session) executeClose(ctx context.Context, wasOpen bool, res *lifecycleResult) error {
	if !wasOpen {
		<-s.openDone
	} else {
		s.waitDrained()
	}

	s.mu.Lock()
	log := s.log
	closeErr := s.openCloseErr
	s.mu.Unlock()

	if log != nil {
		closeErr = log.Close(ctx)
	}

	s.mu.Lock()
	s.state = stateClosed
	s.op = nil
	s.closedRes = res
	s.mu.Unlock()
	return closeErr
}

func waitLifecycleResult(ctx context.Context, res *lifecycleResult) error {
	select {
	case <-res.done:
		return res.err
	default:
	}
	select {
	case <-res.done:
		return res.err
	case <-ctx.Done():
		return ctx.Err()
	}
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

// Primary 返回主代理实体。
func (s *Session) Primary() *Agent { return s.primary }

// RegisterSubagent 同步落盘子代理首条委派指令（作为子运行开始分界）并返回新建子代理实体。
func (s *Session) RegisterSubagent(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	directive core.HistoryEntry,
) (*Agent, error) {
	s.mu.Lock()
	if s.state != stateOpen {
		err := s.stateConflictErrorLocked()
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()

	if _, err := s.log.AppendAndSync(ctx, agentID, header, directive); err != nil {
		return nil, err
	}
	return newAgent(agentID, header, true, "", core.AgentTotals{}), nil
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

// SetApprovalMode 串行化单会话审批更新：先在锁外持久化 SQLite，成功后再原子发布内存值；
// 并发写竞争返回 request.conflict，持久化失败不改内存。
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

func (s *Session) abortOpen(openCloseErr error) {
	s.mu.Lock()
	if s.state == stateClosing {
		// 关闭方已接管：资源已释放，仅传递可能的关闭错误并唤醒关闭方。
		s.openCloseErr = openCloseErr
		close(s.openDone)
		s.mu.Unlock()
		return
	}
	s.state = stateClosed
	close(s.openDone)
	s.mu.Unlock()
}
