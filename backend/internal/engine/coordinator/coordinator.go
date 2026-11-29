// Package coordinator 协调进程内 Run 执行、审批等待和内存输入队列交接。
package coordinator

import (
	"context"
	"errors"
	"maps"
	"praxis/internal/engine/approval"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/loop"
	runmodel "praxis/internal/engine/run"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/logging"
	"praxis/internal/model"
	"praxis/internal/project"
	"praxis/internal/security"
	"praxis/internal/task"
	"praxis/internal/tools"
	"slices"
	"sync"
	"time"
)

var (
	errCoordinatorClosed = errors.New("execution coordinator is closed")
	errRunInterrupted    = runmodel.ErrInterrupted
)

type ProjectStore interface {
	Get(context.Context, identity.ProjectID) (project.Project, error)
}

type SessionStore interface {
	Get(context.Context, identity.SessionID) (sessionmodel.SessionInfo, error)
	SetModelChoice(context.Context, identity.SessionID, model.Choice, time.Time) error
	// UpdateTitle 仅当原标题等于 expectedTitle 时原子更新；未匹配时返回 ErrRequestConflict。
	UpdateTitle(ctx context.Context, id identity.SessionID, expectedTitle, title string, at time.Time) error
	SetApprovalMode(context.Context, identity.SessionID, *security.ApprovalMode, time.Time) (sessionmodel.SessionInfo, error)
}

// SessionLoader 打开并恢复会话历史，仅由负责运行期会话生命周期的协调器调用。
type SessionLoader interface {
	Load(context.Context, identity.SessionID) (*sessionmodel.Session, error)
}

// SystemToolProvider 只提供按角色读取系统工具的能力，不暴露注册入口。
type SystemToolProvider interface {
	SystemTools(tools.AgentRole) []tools.Tool
}

type Config struct {
	SystemTools       SystemToolProvider
	Tools             *toolexecution.Executor
	Approvals         *approval.Gate
	LoadConfig        func(context.Context) (*sessionmodel.Configuration, error)
	SessionRecords    SessionStore
	SessionLoader     SessionLoader
	Projects          ProjectStore
	Loop              *loop.Runner
	Emitter           *event.Emitter
	RunDependencies   runmodel.Dependencies
	HookDispatcher    *hook.Dispatcher
	Logger            *logging.Logger
	TransitionTimeout time.Duration
	ShutdownTimeout   time.Duration
	ActiveSubagents   int
}

// Coordinator 统一拥有队列调度、执行忙闲状态和取消句柄。
type Coordinator struct {
	systemTools       SystemToolProvider
	tools             *toolexecution.Executor
	approvals         *approval.Gate
	loadConfig        func(context.Context) (*sessionmodel.Configuration, error)
	sessionRecords    SessionStore
	sessionLoader     SessionLoader
	projects          ProjectStore
	loop              *loop.Runner
	emitter           *event.Emitter
	runDependencies   runmodel.Dependencies
	hookDispatcher    *hook.Dispatcher
	logger            *logging.Logger
	transitionTimeout time.Duration
	shutdownTimeout   time.Duration
	activeSubagents   int

	// mu 仅保护全局纯内存索引、队列状态与计数；持有期间不跨 I/O 或阻塞等待。
	mu           sync.Mutex
	closed       bool
	sessionLocks map[identity.SessionID]*sessionLock
	sessions     map[identity.SessionID]*sessionRuntime
	running      sync.WaitGroup
}

// sessionLock 按 SessionID 隔离，允许跨存储、配置 I/O 串行化同会话状态变更，不阻塞其他会话。
// 会话锁不覆盖模型或工具执行、历史查询及审批。
type sessionLock struct {
	// held 是容量为 1 的互斥信号量：写入加锁、读取解锁，等待时支持 ctx 取消或超时。
	held chan struct{}
	// refs 由 mu 保护，统计持有者与等待者总数。
	refs int
}

func (s *Coordinator) lockSession(ctx context.Context, id identity.SessionID) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, s.transitionTimeout)
	defer cancel()
	s.mu.Lock()
	lock := s.sessionLocks[id]
	if lock == nil {
		lock = &sessionLock{held: make(chan struct{}, 1)}
		s.sessionLocks[id] = lock
	}
	lock.refs++
	// 先释放全局 mu，再通过 select 同时等待会话锁与 ctx.Done() 取消或超时。
	s.mu.Unlock()

	select {
	case lock.held <- struct{}{}:
		// 两个分支同时就绪时 select 随机选择，抢到锁后仍需确认 ctx 未结束。
		if err := ctx.Err(); err != nil {
			<-lock.held
			s.releaseSessionLock(id, lock)
			return nil, err
		}
		return func() {
			<-lock.held
			s.releaseSessionLock(id, lock)
		}, nil
	case <-ctx.Done():
		s.releaseSessionLock(id, lock)
		return nil, ctx.Err()
	}
}

func (s *Coordinator) releaseSessionLock(id identity.SessionID, lock *sessionLock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock.refs--
	// 引用归零才删除，避免误删仍有等待者的锁对象，导致同会话出现两把锁。
	if lock.refs == 0 {
		delete(s.sessionLocks, id)
	}
}

// activeRun 是会话持有的执行控制句柄，不提供运行状态查询。
type activeRun struct {
	run         *runmodel.Run // 在提交准备事实前登记，由 mu 保护。
	onDone      func() error
	session     *sessionmodel.Session
	projectPath string
	subagents   *runmodel.Subagents

	config *sessionmodel.Configuration
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
}

func newActiveRun(ctx context.Context, session *sessionmodel.Session, projectPath string, subagents *runmodel.Subagents) *activeRun {
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	return &activeRun{
		session:     session,
		projectPath: projectPath,
		subagents:   subagents,
		ctx:         runCtx,
		cancel:      cancel,
		done:        make(chan struct{}),
	}
}

func NewCoordinator(config Config) *Coordinator {
	return &Coordinator{
		systemTools:       config.SystemTools,
		tools:             config.Tools,
		approvals:         config.Approvals,
		loadConfig:        config.LoadConfig,
		sessionRecords:    config.SessionRecords,
		sessionLoader:     config.SessionLoader,
		projects:          config.Projects,
		loop:              config.Loop,
		emitter:           config.Emitter,
		sessionLocks:      make(map[identity.SessionID]*sessionLock),
		sessions:          make(map[identity.SessionID]*sessionRuntime),
		runDependencies:   config.RunDependencies,
		hookDispatcher:    config.HookDispatcher,
		logger:            config.Logger,
		transitionTimeout: config.TransitionTimeout,
		shutdownTimeout:   config.ShutdownTimeout,
		activeSubagents:   config.ActiveSubagents,
	}
}

// enter 将前台会话操作和队列准备计入关闭等待，禁止关闭存储后继续写入。
func (r *Coordinator) enter() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errCoordinatorClosed
	}
	r.running.Add(1)
	return nil
}

// launchLocked 只接收已由调度器标记忙碌的执行，不再竞争槽位；调用方持有 mu。
func (r *Coordinator) launchLocked(run *runmodel.Run, active *activeRun) error {
	if r.closed {
		return errCoordinatorClosed
	}
	run.BindCancellation(active.cancel)
	r.running.Go(func() { r.run(active.ctx, run, active) })
	return nil
}

// Close 拒绝新请求，取消所有运行，并等待已接纳的会话操作、准备和结算操作退出。
// 超时后资源仍由 Application 保留，后续 Close 可以继续等待。
func (r *Coordinator) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	executions := make([]*activeRun, 0, len(r.sessions))
	subagents := make([]*runmodel.Subagents, 0, len(r.sessions))
	for _, runtime := range r.sessions {
		if runtime.active != nil {
			executions = append(executions, runtime.active)
		}
		subagents = append(subagents, runtime.subagents)
	}
	r.mu.Unlock()
	for _, active := range executions {
		active.cancel(context.Canceled)
	}
	for _, children := range subagents {
		children.CancelAll(context.Canceled)
	}
	done := make(chan struct{})
	go func() { r.running.Wait(); close(done) }()
	select {
	case <-done:
		r.mu.Lock()
		ids := slices.Collect(maps.Keys(r.sessions))
		clear(r.sessionLocks)
		r.mu.Unlock()
		var closeErr error
		for _, id := range ids {
			if ctx.Err() != nil {
				break
			}
			closeErr = errors.Join(closeErr, r.releaseSession(ctx, id))
		}
		return errors.Join(closeErr, ctx.Err())
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sessionRuntime 由协调器持有，存续于会话加载到释放之间。
type sessionRuntime struct {
	sessionID   identity.SessionID
	session     *sessionmodel.Session
	projectPath string // 加载时确定，会话打开期间主执行和子执行共用同一目录。
	queue       task.TaskQueue
	active      *activeRun
	subagents   *runmodel.Subagents
	closing     bool
}
