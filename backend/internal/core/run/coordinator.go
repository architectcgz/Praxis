// Package run 管理会话提交资格、主子任务执行、工具协作及终态结算。
package run

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/core/run/approval"
	"praxis/internal/core/run/hook"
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
	Config       *config.Config
	Registry     *tools.ToolRegistry
	ModelClient  modelcall.Client
	Loop         *Loop
	ApprovalGate *approval.Gate
	Hooks        *hook.Dispatcher
	Emitter      func(core.Event)
}

type Coordinator struct {
	deps   CoordinatorDependencies
	mu     sync.Mutex
	closed bool
	slots  map[string]*mainSlot
}

// 主槽从接纳一直占用至 AfterRun 返回。所有可变字段归 Coordinator.mu，不跨外部调用。
type mainSlot struct {
	ctx        context.Context
	cancel     context.CancelCauseFunc
	done       chan struct{}
	sess       *session.Session
	input      hook.UserInput
	model      core.ModelConfig
	committing bool
	stopping   bool
	run        *Run
}

type StartMainRunRequest struct {
	Prompt string
	Model  core.ModelChoice
}

type SubmitResult struct {
	RunID string `json:"runId"`
}

func NewCoordinator(deps CoordinatorDependencies) *Coordinator {
	return &Coordinator{deps: deps, slots: make(map[string]*mainSlot)}
}

func (c *Coordinator) CurrentConfig() *config.Config { return c.deps.Config }

// StartMainRun 由 SDK 持会话短操作资格调用，接纳后请求取消不再影响任务。
func (c *Coordinator) StartMainRun(
	ctx context.Context, sess *session.Session, req StartMainRunRequest,
) (SubmitResult, error) {
	model, err := c.deps.Config.Catalog.Get(req.Model)
	if err != nil {
		return SubmitResult{}, err
	}
	input := hook.UserInput{
		ProjectID: sess.ProjectID(),
		SessionID: sess.ID(),
		AgentID:   sess.Primary().ID(),
		RunID:     platform.NewRunID(),
		Prompt:    req.Prompt,
	}
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return SubmitResult{}, err
	}
	if c.closed {
		c.mu.Unlock()
		return SubmitResult{}, core.NewError(core.ErrConflict, nil, nil)
	}
	if c.slots[input.SessionID] != nil {
		c.mu.Unlock()
		return SubmitResult{}, core.NewError(core.ErrAgentExecuting, nil, nil)
	}
	task, cancel := context.WithCancelCause(context.Background())
	slot := &mainSlot{
		ctx:    task,
		cancel: cancel,
		done:   make(chan struct{}),
		sess:   sess,
		input:  input,
		model:  model,
	}
	c.slots[input.SessionID] = slot
	c.mu.Unlock()
	go c.submit(slot)
	return SubmitResult{RunID: input.RunID}, nil
}

func (c *Coordinator) submit(slot *mainSlot) {
	defer c.release(slot)
	input := slot.input
	input.First = !slot.sess.Primary().HasHistory()
	if err := c.commitInput(slot, input); err != nil {
		c.deps.Emitter(core.Event{
			Source: core.EventSource{
				ProjectID: input.ProjectID,
				SessionID: input.SessionID,
				AgentID:   input.AgentID,
				RunID:     input.RunID,
			},
			Payload: core.RunNotStarted{Error: submitFailure(err)},
		})
		return
	}
	r := c.newMainRun(slot)
	c.mu.Lock()
	slot.run = r
	c.mu.Unlock()
	r.emit("", core.RunStarted{StartedAt: r.startedAt})
	// 写入中收到停止也必须观察本次成功提交，普通命名不受该停止信号撤销。
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	err := c.deps.Hooks.AfterUserInput(ctx, input)
	cancel()
	if err != nil {
		slog.Warn("input observer failed", "run", input.RunID, "code", core.CodeOf(err))
	}
	r.execute()
}

func (c *Coordinator) commitInput(slot *mainSlot, input hook.UserInput) error {
	err := c.deps.Hooks.BeforeUserInput(slot.ctx, input)
	if cause := slot.ctx.Err(); cause != nil {
		if errors.Is(cause, context.DeadlineExceeded) {
			return core.NewError(core.ErrRequestTimeout, nil, cause)
		}
		return cause
	}
	if err != nil {
		return inputError(err, input.Prompt)
	}
	if err := slot.sess.BeginInputCommit(); err != nil {
		return err
	}
	// 会话关门与任务取消是两个独立判定点，不能持会话锁再进入调度器。
	c.mu.Lock()
	if slot.stopping {
		c.mu.Unlock()
		return context.Canceled
	}
	slot.committing = true
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	entry := core.NewMessageEntry(time.Now().UTC(), core.Message{
		Role:    core.MessageRoleUser,
		Content: []core.ContentBlock{core.NewTextBlock(input.Prompt)},
	})
	_, err = slot.sess.AppendHistoryAndSync(ctx, slot.sess.Primary(), input.RunID, entry)
	if err != nil {
		return core.NewError(core.ErrStorageError, nil, err)
	}
	return nil
}

func inputError(err error, prompt string) error {
	var message string
	if rejected, ok := errors.AsType[hook.InputRejection](err); ok {
		message = rejected.Message
	} else if rejected, ok := errors.AsType[*hook.InputRejection](err); ok && rejected != nil {
		message = rejected.Message
	} else {
		return core.NewError(core.ErrInternal, nil, err)
	}
	// 仅接受专用用户提示。处理器负责内容脱敏，禁止将诊断字符串用作回退值。
	message = strings.TrimSpace(message)
	var params map[string]any
	if message != "" && len(message) <= 512 && utf8.ValidString(message) &&
		!strings.ContainsFunc(message, unicode.IsControl) && !strings.Contains(message, strings.TrimSpace(prompt)) {
		params = map[string]any{core.ErrParamMessage: message}
	}
	return core.NewError(core.ErrInputRejected, params, nil)
}

func (c *Coordinator) release(slot *mainSlot) {
	slot.cancel(errExecutionCancelled)
	c.mu.Lock()
	delete(c.slots, slot.input.SessionID)
	close(slot.done)
	c.mu.Unlock()
}
