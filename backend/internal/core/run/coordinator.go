// Package run 管理会话提交资格、主子任务执行、工具协作及终态结算。
package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"praxis/core"
	modelctx "praxis/internal/context"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
	"praxis/internal/core/run/toolexecution"
	"praxis/internal/core/session"
	"praxis/internal/modelcall"
	"praxis/internal/platform"
	"praxis/internal/tools"
)

const (
	commitTimeout      = 30 * time.Second
	summaryTimeout     = 2 * time.Minute
	maxTurns           = 100
	maxActiveSubagents = 10
)

var defaultRetryPolicy = modelcall.RetryPolicy{
	MaxAttempts:    8,
	RequestTimeout: 10 * time.Minute,
	Backoffs: []time.Duration{
		1 * time.Second,
		3 * time.Second,
		5 * time.Second,
		10 * time.Second,
		30 * time.Second,
	},
}

type CoordinatorDependencies struct {
	Catalog           *core.ModelCatalog
	Agents            core.AgentDefinitions
	Registry          *tools.ToolRegistry
	ModelClient       modelcall.Client
	Compressor        *modelctx.Compressor
	Executor          *toolexecution.Executor
	ApprovalGate      *approval.Gate
	Hooks             *hook.RunDispatcher
	BuildSystemPrompt func(workDir string) string
}

type Coordinator struct {
	deps   CoordinatorDependencies
	mu     sync.Mutex
	closed bool
	slots  map[string]*mainSlot
}

type slotKind uint8

const (
	slotRun slotKind = iota + 1
	slotCompaction
)

// 主槽从接纳一直占用至 AfterRun 返回或主动压缩退出。所有可变字段归 Coordinator.mu，不跨外部调用。
type mainSlot struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	done      chan struct{}
	kind      slotKind
	sessionID string
	agentID   string
	runID     string
	sess      *session.Session
	model     core.ModelConfig
	stopCause error
	run       *agentRun
}

type MainRunRequest struct {
	Prompt            string
	Model             core.ModelChoice
	ExtraSystemPrompt string
	OnEvent           func(core.Event)
}

// MainRunResult 描述单次主任务终态结算后的结果、答复正文与统计快照。
type MainRunResult struct {
	RunID      string
	Outcome    core.RunOutcome
	Committed  bool
	FinalText  string
	Error      *core.Failure
	Stats      core.RunStats
	Totals     core.AgentTotals
	DurationMS int64
}

// MainRun 表示一次已完成用户输入落盘并启动后台执行的主任务句柄。
// 调用方释放会话短操作资格后通过 Wait 等待终态结果；调用方取消等待不会隐式取消已接纳任务。
type MainRun struct {
	runID  string
	done   chan struct{}
	result MainRunResult
}

// RunID 返回本次主任务已分配的只读执行标识。
func (m *MainRun) RunID() string {
	return m.runID
}

// Wait 阻塞等待主任务完成结算并释放主槽后返回完整 MainRunResult；
// 仅当调用方自身 ctx 提前取消或超时且任务尚未结束时返回 ctx.Err()，不隐式取消已接纳主任务。
func (m *MainRun) Wait(ctx context.Context) (MainRunResult, error) {
	select {
	case <-m.done:
		return m.result, nil
	default:
	}
	select {
	case <-m.done:
		return m.result, nil
	case <-ctx.Done():
		return MainRunResult{}, ctx.Err()
	}
}

func NewCoordinator(deps CoordinatorDependencies) *Coordinator {
	return &Coordinator{deps: deps, slots: make(map[string]*mainSlot)}
}

// StartMainRun 持会话短操作资格同步完成模型核验、主槽占用、前置输入检查与原始用户消息刷盘，
// 任一步失败立即释放主槽并直接返回 error；落盘成功后同步构造执行体并启动后台执行，返回 *MainRun 句柄。
func (c *Coordinator) StartMainRun(
	ctx context.Context,
	sess *session.Session,
	req MainRunRequest,
) (*MainRun, error) {
	emit := req.OnEvent
	if emit == nil {
		emit = func(core.Event) {}
	}
	slot, err := c.acquireMainSlot(ctx, sess, req.Model, slotRun)
	if err != nil {
		return nil, err
	}
	input := hook.UserInput{
		SessionID: slot.sessionID,
		AgentID:   slot.agentID,
		RunID:     slot.runID,
		Prompt:    req.Prompt,
		First:     !slot.sess.Primary().HasHistory(),
	}
	if err := c.commitInput(ctx, slot, input); err != nil {
		c.release(slot)
		return nil, err
	}
	r := c.newMainRun(slot, req.Prompt, req.ExtraSystemPrompt, emit)
	c.mu.Lock()
	slot.run = r
	c.mu.Unlock()
	handle := &MainRun{
		runID: slot.runID,
		done:  make(chan struct{}),
	}
	go c.runMain(slot, r, input, handle)
	return handle, nil
}

func (c *Coordinator) systemPrompt(workDir, extra string) string {
	var base string
	if c.deps.BuildSystemPrompt != nil {
		base = c.deps.BuildSystemPrompt(workDir)
	} else {
		base = c.deps.Agents.Primary().Instructions
	}
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return base
	}
	return base + "\n\n" + extra
}

func (c *Coordinator) acquireMainSlot(
	ctx context.Context,
	sess *session.Session,
	modelChoice core.ModelChoice,
	kind slotKind,
) (*mainSlot, error) {
	model, err := c.deps.Catalog.Get(modelChoice)
	if err != nil {
		return nil, err
	}
	sessionID := sess.ID()
	agentID := sess.Primary().ID()
	var runID string
	if kind == slotRun {
		runID = platform.NewRunID()
	}

	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.closed {
		c.mu.Unlock()
		return nil, core.NewError(
			core.ErrConflict,
			map[string]any{core.ErrParamReason: "application_closing"},
			nil,
		)
	}
	if c.slots[sessionID] != nil {
		c.mu.Unlock()
		return nil, core.NewError(core.ErrAgentExecuting, nil, nil)
	}
	task, cancel := context.WithCancelCause(context.Background())
	slot := &mainSlot{
		ctx:       task,
		cancel:    cancel,
		done:      make(chan struct{}),
		kind:      kind,
		sessionID: sessionID,
		agentID:   agentID,
		runID:     runID,
		sess:      sess,
		model:     model,
	}
	c.slots[sessionID] = slot
	c.mu.Unlock()
	return slot, nil
}

func (c *Coordinator) runMain(slot *mainSlot, r *agentRun, input hook.UserInput, handle *MainRun) {
	defer func() {
		// 先释放主槽再唤醒等待者，保证调用方从 Wait 返回后立即发起下一次任务绝不误撞忙态。
		c.release(slot)
		close(handle.done)
	}()
	r.emit("", core.RunStarted{StartedAt: r.startedAt})
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	c.deps.Hooks.AfterUserInput(ctx, input)
	cancel()
	handle.result = r.execute()
}

func (c *Coordinator) commitInput(ctx context.Context, slot *mainSlot, input hook.UserInput) error {
	checkCtx, cancelCheck := context.WithCancelCause(ctx)
	stopWatch := context.AfterFunc(slot.ctx, func() {
		cancelCheck(context.Cause(slot.ctx))
	})
	err := c.deps.Hooks.BeforeUserInput(checkCtx, input)
	stopWatch()
	cancelCheck(nil)

	if slot.ctx.Err() != nil {
		return slotCancelError(context.Cause(slot.ctx))
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		return inputError(err, input.Prompt)
	}
	if err := slot.sess.BeginInputCommit(); err != nil {
		return err
	}
	// 会话关门与任务取消是两个独立判定点，不能持会话锁再进入调度器。
	c.mu.Lock()
	cause := slot.stopCause
	c.mu.Unlock()
	if cause != nil {
		return slotCancelError(cause)
	}
	commitCtx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	entry := core.NewMessageEntry(time.Now().UTC(), core.Message{
		Role:    core.MessageRoleUser,
		Content: []core.ContentBlock{core.NewTextBlock(input.Prompt)},
	})
	_, err = slot.sess.AppendHistoryAndSync(commitCtx, slot.sess.Primary(), entry)
	if err != nil {
		if commitCtx.Err() != nil {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("append user input timed out: %v", err),
			)
		}
		if core.CodeOf(err) != "" {
			return fmt.Errorf("append user input: %w", err)
		}
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("append user input: %w", err))
	}
	return nil
}

func slotCancelError(cause error) error {
	if errors.Is(cause, errMainUserStopped) {
		return core.NewError(core.ErrRequestCanceled, nil, cause)
	}
	return core.NewError(core.ErrExecutionCancelled, nil, cause)
}

func inputError(err error, prompt string) error {
	var message string
	if rejected, ok := errors.AsType[hook.InputRejection](err); ok {
		message = rejected.Message
	} else if rejected, ok := errors.AsType[*hook.InputRejection](err); ok && rejected != nil {
		message = rejected.Message
	} else if core.CodeOf(err) != "" {
		return fmt.Errorf("before user input: %w", err)
	} else {
		return core.NewError(core.ErrInternal, nil, err)
	}
	// 仅接受专用用户提示。处理器负责内容脱敏，禁止将诊断字符串用作回退值。
	message = strings.TrimSpace(message)
	trimmedPrompt := strings.TrimSpace(prompt)
	echoed := trimmedPrompt != "" &&
		(strings.EqualFold(message, trimmedPrompt) ||
			(len(trimmedPrompt) >= 8 && strings.Contains(message, trimmedPrompt)))
	var params map[string]any
	if message != "" && len(message) <= 512 && utf8.ValidString(message) &&
		!strings.ContainsFunc(message, unicode.IsControl) && !echoed {
		params = map[string]any{core.ErrParamMessage: message}
	}
	return core.NewError(core.ErrInputRejected, params, nil)
}

func (c *Coordinator) release(slot *mainSlot) {
	slot.cancel(errExecutionCancelled)
	c.mu.Lock()
	delete(c.slots, slot.sessionID)
	close(slot.done)
	c.mu.Unlock()
}
