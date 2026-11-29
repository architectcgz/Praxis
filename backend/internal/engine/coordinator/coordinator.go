// Package coordinator 协调进程内 Run 执行、审批等待和会话生命周期。
package coordinator

import (
	"context"
	"errors"
	"maps"
	"praxis/internal/agent"
	"praxis/internal/engine/approval"
	"praxis/internal/engine/hook"
	"praxis/internal/engine/loop"
	runmodel "praxis/internal/engine/run"
	sessionmodel "praxis/internal/engine/session"
	"praxis/internal/engine/toolexecution"
	"praxis/internal/errorcode"
	"praxis/internal/event"
	"praxis/internal/identity"
	"praxis/internal/logging"
	"praxis/internal/model"
	"praxis/internal/project"
	"praxis/internal/provider"
	"praxis/internal/security"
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

// Coordinator 统一拥有执行忙闲状态、审批等待和取消句柄。
type Coordinator struct {
	systemTools       SystemToolProvider
	tools             *toolexecution.Executor
	approvals         *approval.Gate
	hookDispatcher    *hook.Dispatcher
	sessionRecords    SessionStore
	sessionLoader     SessionLoader
	projects          ProjectStore
	loop              *loop.Runner
	emitter           *event.Emitter
	runDependencies   runmodel.Dependencies
	logger            *logging.Logger
	transitionTimeout time.Duration
	shutdownTimeout   time.Duration
	activeSubagents   int

	// mu 仅保护全局纯内存索引、执行状态与计数；持有期间不跨 I/O 或阻塞等待。
	mu           sync.Mutex
	closed       bool
	reloading    bool
	sessionLocks map[identity.SessionID]*sessionLock
	sessions     map[identity.SessionID]*sessionRuntime
	running      sync.WaitGroup
}

// sessionLock 按 SessionID 隔离，允许跨存储 I/O 串行化同会话状态变更，不阻塞其他会话。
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

// RunConfig 是单次执行开始时解析的只读依赖，不属于会话持久化数据。
type RunConfig struct {
	Model              model.Config
	Provider           provider.Provider
	Definitions        agent.AgentDefinitions
	Tools              tools.ToolCatalog
	GlobalApprovalMode security.ApprovalMode
}

type StartRunInput struct {
	SessionID    identity.SessionID
	SubmissionID identity.TaskID
	Prompt       string
}

type SessionApprovalSnapshot struct {
	SessionID        identity.SessionID
	ApprovalOverride *security.ApprovalMode
}

// activeRun 是会话持有的执行控制句柄，不提供运行状态查询。
type activeRun struct {
	run         *runmodel.Run // 在提交准备事实前登记，由 mu 保护。
	onDone      func() error
	session     *sessionmodel.Session
	projectPath string
	subagents   *runmodel.Subagents

	config RunConfig
	tools  tools.ToolCatalog
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
}

func newActiveRun(ctx context.Context, session *sessionmodel.Session, projectPath string, subagents *runmodel.Subagents, config RunConfig) *activeRun {
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	return &activeRun{
		session:     session,
		projectPath: projectPath,
		subagents:   subagents,
		config:      config,
		tools:       config.Tools,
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

// enter 将前台会话操作和执行准备计入关闭等待，禁止关闭存储后继续写入。
func (r *Coordinator) enter() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errCoordinatorClosed
	}
	r.running.Add(1)
	return nil
}

// BeginReload 只负责执行准入与资源存活；配置加载和发布由配置服务完成。
func (s *Coordinator) BeginReload() (func(bool) []SessionApprovalSnapshot, error) {
	if err := s.enter(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	var err error
	switch {
	case s.closed:
		err = errCoordinatorClosed
	case s.reloading:
		err = errorcode.ErrRequestConflict
	default:
		for _, runtime := range s.sessions {
			if runtime.active != nil || runtime.subagents.Active() {
				err = agent.ErrExecuting
				break
			}
		}
	}
	if err != nil {
		s.mu.Unlock()
		s.running.Done()
		return nil, err
	}
	s.reloading = true
	s.mu.Unlock()
	return func(reloaded bool) []SessionApprovalSnapshot {
		s.mu.Lock()
		var snapshots []SessionApprovalSnapshot
		if reloaded {
			snapshots = make([]SessionApprovalSnapshot, 0, len(s.sessions))
			for id, runtime := range s.sessions {
				snapshots = append(snapshots, SessionApprovalSnapshot{
					SessionID:        id,
					ApprovalOverride: runtime.session.ApprovalOverride(),
				})
			}
		}
		s.reloading = false
		s.mu.Unlock()
		s.running.Done()
		return snapshots
	}, nil
}

// launchLocked 的调用方已持有会话锁和 mu，并确认执行仍可启动。
func (r *Coordinator) launchLocked(run *runmodel.Run, active *activeRun) {
	run.BindCancellation(active.cancel)
	r.running.Go(func() { r.run(active.ctx, run, active) })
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
	active      *activeRun
	subagents   *runmodel.Subagents
	closing     bool
}
