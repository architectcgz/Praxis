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
	Emitter           func(core.Event)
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
	ctx        context.Context
	cancel     context.CancelCauseFunc
	done       chan struct{}
	kind       slotKind
	sessionID  string
	agentID    string
	runID      string
	sess       *session.Session
	model      core.ModelConfig
	committing bool
	stopCause  error
	run        *Run
}

type StartMainRunRequest struct {
	Prompt            string
	Model             core.ModelChoice
	ExtraSystemPrompt string
}

type SubmitResult struct {
	RunID string `json:"runId"`
}

func NewCoordinator(deps CoordinatorDependencies) *Coordinator {
	return &Coordinator{deps: deps, slots: make(map[string]*mainSlot)}
}

// StartMainRun 持会话短操作资格调用，接纳后请求取消不再影响任务。
func (c *Coordinator) StartMainRun(
	ctx context.Context, sess *session.Session, req StartMainRunRequest,
) (SubmitResult, error) {
	slot, err := c.acquireMainSlot(ctx, sess, req.Model, slotRun)
	if err != nil {
		return SubmitResult{}, err
	}
	go c.submit(slot, req.Prompt, req.ExtraSystemPrompt)
	return SubmitResult{RunID: slot.runID}, nil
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

func (c *Coordinator) submit(slot *mainSlot, prompt, extraSystemPrompt string) {
	defer c.release(slot)
	input := hook.UserInput{
		SessionID: slot.sessionID,
		AgentID:   slot.agentID,
		RunID:     slot.runID,
		Prompt:    prompt,
		First:     !slot.sess.Primary().HasHistory(),
	}
	if err := c.commitInput(slot, input); err != nil {
		c.deps.Emitter(core.Event{
			Source: core.EventSource{
				SessionID: input.SessionID,
				AgentID:   input.AgentID,
				RunID:     input.RunID,
			},
			Payload: core.RunNotStarted{Error: submitFailure(err)},
		})
		return
	}
	r := c.newMainRun(slot, prompt, extraSystemPrompt)
	c.mu.Lock()
	slot.run = r
	c.mu.Unlock()
	r.emit("", core.RunStarted{StartedAt: r.startedAt})
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	c.deps.Hooks.AfterUserInput(ctx, input)
	cancel()
	r.execute()
}

func (c *Coordinator) commitInput(slot *mainSlot, input hook.UserInput) error {
	err := c.deps.Hooks.BeforeUserInput(slot.ctx, input)
	if slot.ctx.Err() != nil {
		return context.Cause(slot.ctx)
	}
	if err != nil {
		return inputError(err, input.Prompt)
	}
	if err := slot.sess.BeginInputCommit(); err != nil {
		return err
	}
	// 会话关门与任务取消是两个独立判定点，不能持会话锁再进入调度器。
	c.mu.Lock()
	if slot.stopCause != nil {
		cause := slot.stopCause
		c.mu.Unlock()
		return cause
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
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(err, ctxErr) {
				return fmt.Errorf("append user input: %w", err)
			}
			return fmt.Errorf("append user input: %w (cause: %v)", ctxErr, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || core.CodeOf(err) != "" {
			return fmt.Errorf("append user input: %w", err)
		}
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
