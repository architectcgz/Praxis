package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	modelctx "praxis/internal/context"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
	"praxis/internal/toolexec"
)

const (
	defaultMaxTurns    = 30
	summaryCallTimeout = 90 * time.Second
)

// RunOptions 定义单次无状态 ReAct 循环的执行身份、模型、工具集与持久化回调。
type RunOptions struct {
	Room              core.RoomMeta
	Agent             core.AgentDefinition
	Model             core.ModelSpec
	SystemPrompt      string
	Tools             *toolcore.ToolSet
	AllowedSkillDirs  []string
	DataRoot          string
	UserInput         string
	Origin            string
	RunID             string
	MaxTurns          int
	TurnTimeout       time.Duration
	SuppressPassToken bool
	DisableCompact    bool
	LastCompactedSeq  int64
	Authorizer        toolexec.Authorizer
	OnEvent           func(core.StreamEvent)
	OnStatus          func(core.RoomStatus)
	Persist           func(rec core.TranscriptRecord, sync bool) (core.TranscriptRecord, error)
}

// RunResult 汇总单次智能体 ReAct 运行的最终文本、活跃记录视图、统计消耗与终态。
type RunResult struct {
	RunID            string
	AgentID          string
	Speaker          string
	FinalText        string
	Outcome          string
	Passed           bool
	Turns            int
	ToolCalls        int
	LatencyMS        int64
	Usage            core.Usage
	LoadedSkills     []string
	ActiveRecords    []core.TranscriptRecord
	LastCompactedSeq int64
	Err              error
}

// RunLoop 封装无状态单智能体多轮 ReAct 执行引擎，可被 C2C、群聊、定时任务与 ask_agent 复用。
type RunLoop struct {
	Model      ModelCaller
	Executor   *toolexec.Executor
	Compressor *modelctx.Compressor
	Spill      *toolcore.OutputSpill
}

// Execute 运行多轮 ReAct 迭代，自动处理预算压缩、工具批执行、遥测 Trace 记录与 run_end 结算。
func (l RunLoop) Execute(
	ctx context.Context,
	initialRecords []core.TranscriptRecord,
	opts RunOptions,
) RunResult {
	span := platform.StartSpan()
	if opts.RunID == "" {
		opts.RunID = platform.NewRunID()
	}
	maxTurns := opts.MaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultMaxTurns
	}
	speaker := opts.Agent.Name
	if speaker == "" {
		speaker = opts.Agent.ID
	}

	activeRecords := slices.Clone(initialRecords)
	modelCtx := modelctx.BuildForAgent(opts.Agent.ID, opts.SystemPrompt, activeRecords)
	budget := modelctx.NewBudget()

	result := RunResult{
		RunID:            opts.RunID,
		AgentID:          opts.Agent.ID,
		Speaker:          speaker,
		Outcome:          core.OutcomeCompleted,
		LastCompactedSeq: opts.LastCompactedSeq,
	}

	var runErr error
	for turn := 1; turn <= maxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			runErr = err
			break
		}

		emitStatus(opts.OnStatus, core.RoomStatus{
			RoomID:    opts.Room.ID,
			Kind:      core.RoomRunning,
			AgentID:   opts.Agent.ID,
			Speaker:   speaker,
			Turn:      turn,
			UpdatedAt: time.Now().UTC(),
		})
		emitEvent(opts.OnEvent, core.StreamEvent{
			Kind:    core.EventTurnStarted,
			RoomID:  opts.Room.ID,
			RunID:   opts.RunID,
			AgentID: opts.Agent.ID,
			Speaker: speaker,
			Turn:    turn,
			At:      time.Now().UTC(),
		})

		shapeKey, compErr := l.ensureBudget(
			ctx,
			&activeRecords,
			&modelCtx,
			budget,
			&result,
			opts,
		)
		if compErr != nil {
			runErr = compErr
			break
		}

		resp, callErr := l.streamModelTurn(ctx, opts, speaker, turn, modelCtx.Records)
		result.Usage = result.Usage.Add(resp.Usage)
		if resp.Attempts > 1 {
			_ = persistTrace(opts.Persist, opts.RunID, opts.Agent.ID, "retry", map[string]any{
				"attempts": resp.Attempts,
				"model":    opts.Model.Ref(),
				"turn":     turn,
			})
		}
		if callErr != nil {
			runErr = callErr
			break
		}

		result.Turns++
		if resp.Usage.Input != nil && *resp.Usage.Input > 0 {
			budget.Observe(shapeKey, modelCtx.Records, int(*resp.Usage.Input))
		}

		calls := extractToolCalls(resp.Blocks)
		if opts.SuppressPassToken && len(calls) == 0 && IsPassReply(resp.Text) {
			result.Passed = true
			break
		}

		assistantRec := buildAssistantRecord(opts, speaker, turn, resp, result.LoadedSkills)
		writtenAssistant, writeErr := persistRecord(opts.Persist, assistantRec, false)
		if writeErr != nil {
			runErr = writeErr
			break
		}
		activeRecords = append(activeRecords, writtenAssistant)
		modelCtx.Append(writtenAssistant)

		if text := strings.TrimSpace(resp.Text); text != "" {
			result.FinalText = text
		}

		if len(calls) == 0 {
			break
		}

		if err := l.runToolsTurn(
			ctx,
			opts,
			speaker,
			turn,
			calls,
			&activeRecords,
			&modelCtx,
			&result,
		); err != nil {
			runErr = err
			break
		}

		if turn == maxTurns {
			runErr = core.NewError(
				core.ErrTimeout,
				"本轮连续工具调用次数超过上限，已中止继续执行。",
				fmt.Errorf("run exceeded max turns (%d)", maxTurns),
			)
		}
	}

	timings := span.End()
	result.LatencyMS = timings.TotalMS
	result.ActiveRecords = activeRecords
	result.Err = runErr

	if runErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(runErr, context.Canceled) {
			result.Outcome = core.OutcomeInterrupted
		} else {
			result.Outcome = core.OutcomeFailed
		}
	}

	// [PASS] 静默退场不落盘 assistant/run_end 对话记录（调用方写入 floor trace 即可）。
	if !result.Passed {
		runEnd := buildRunEndRecord(opts, result)
		if _, err := persistRecord(opts.Persist, runEnd, true); err != nil && result.Err == nil {
			result.Err = err
			result.Outcome = core.OutcomeFailed
		}
	}

	errText := ""
	if result.Err != nil {
		errText = core.UserMessageOf(result.Err)
	}
	emitEvent(opts.OnEvent, core.StreamEvent{
		Kind:    core.EventRunFinished,
		RoomID:  opts.Room.ID,
		RunID:   opts.RunID,
		AgentID: opts.Agent.ID,
		Speaker: speaker,
		Turn:    result.Turns,
		Text:    result.FinalText,
		Outcome: result.Outcome,
		ErrText: errText,
		At:      time.Now().UTC(),
	})

	return result
}

func (l RunLoop) ensureBudget(
	ctx context.Context,
	activeRecords *[]core.TranscriptRecord,
	modelCtx *modelctx.ModelContext,
	budget *modelctx.Budget,
	result *RunResult,
	opts RunOptions,
) ([32]byte, error) {
	toolDefs := opts.Tools.Definitions()
	check, err := budget.Check(opts.Model, opts.SystemPrompt, toolDefs, modelCtx.Records)
	if err != nil || !check.NeedsCompression || opts.DisableCompact || l.Compressor == nil {
		return check.ShapeKey, err
	}

	emitStatus(opts.OnStatus, core.RoomStatus{
		RoomID:    opts.Room.ID,
		Kind:      core.RoomCompacting,
		AgentID:   opts.Agent.ID,
		Speaker:   result.Speaker,
		UpdatedAt: time.Now().UTC(),
	})

	compRes, compErr := l.Compressor.Compress(
		ctx,
		*activeRecords,
		modelctx.CompressOptions{
			RoomID:           opts.Room.ID,
			RoomKind:         opts.Room.Kind,
			AgentID:          opts.Agent.ID,
			WorkDir:          opts.Room.WorkDir,
			Model:            opts.Model,
			SystemPrompt:     opts.SystemPrompt,
			Tools:            toolDefs,
			Budget:           check,
			LastCompactedSeq: result.LastCompactedSeq,
		},
		l.summaryCaller(result),
	)
	if compErr != nil {
		return check.ShapeKey, compErr
	}
	result.LastCompactedSeq = compRes.LastCompactedSeq
	if !compRes.Changed {
		return check.ShapeKey, nil
	}

	written, writeErr := persistRecord(opts.Persist, compRes.Record, true)
	if writeErr != nil {
		return check.ShapeKey, writeErr
	}
	nextActive := make([]core.TranscriptRecord, 0, 1+len(compRes.Retained))
	nextActive = append(nextActive, written)
	nextActive = append(nextActive, compRes.Retained...)
	*activeRecords = nextActive
	*modelCtx = modelctx.BuildForAgent(opts.Agent.ID, opts.SystemPrompt, nextActive)
	budget.Reset()
	return check.ShapeKey, nil
}

func (l RunLoop) streamModelTurn(
	ctx context.Context,
	opts RunOptions,
	speaker string,
	turn int,
	messages []core.TranscriptRecord,
) (ModelResponse, error) {
	if l.Model == nil {
		return ModelResponse{}, core.NewError(
			core.ErrInternal,
			"模型调用器尚未初始化。",
			errors.New("model caller is nil"),
		)
	}

	turnCtx := ctx
	var cancel context.CancelFunc
	if opts.TurnTimeout > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, opts.TurnTimeout)
		defer cancel()
	}

	req := ModelRequest{
		Model:          opts.Model,
		SystemPrompt:   opts.SystemPrompt,
		Messages:       messages,
		Tools:          opts.Tools.Definitions(),
		PromptCacheKey: opts.Room.ID + ":" + opts.Agent.ID,
	}

	passFilter := newPassStreamFilter(opts.SuppressPassToken, func(text string) {
		emitEvent(opts.OnEvent, core.StreamEvent{
			Kind:    core.EventTextDelta,
			RoomID:  opts.Room.ID,
			RunID:   opts.RunID,
			AgentID: opts.Agent.ID,
			Speaker: speaker,
			Turn:    turn,
			Text:    text,
			At:      time.Now().UTC(),
		})
	})

	resp, err := l.Model.Stream(turnCtx, req, func(chunk StreamChunk) {
		switch chunk.Kind {
		case ChunkText:
			passFilter.Write(chunk.Text)
		case ChunkThinking:
			emitEvent(opts.OnEvent, core.StreamEvent{
				Kind:    core.EventThinkingDelta,
				RoomID:  opts.Room.ID,
				RunID:   opts.RunID,
				AgentID: opts.Agent.ID,
				Speaker: speaker,
				Turn:    turn,
				Text:    chunk.Text,
				At:      time.Now().UTC(),
			})
		}
	})
	if err == nil && !(opts.SuppressPassToken && len(extractToolCalls(resp.Blocks)) == 0 && IsPassReply(resp.Text)) {
		passFilter.Flush()
	}
	return resp, err
}

func (l RunLoop) runToolsTurn(
	ctx context.Context,
	opts RunOptions,
	speaker string,
	turn int,
	calls []toolexec.ToolCall,
	activeRecords *[]core.TranscriptRecord,
	modelCtx *modelctx.ModelContext,
	result *RunResult,
) error {
	env := toolcore.Environment{
		RoomID:           opts.Room.ID,
		RoomKind:         opts.Room.Kind,
		AgentID:          opts.Agent.ID,
		WorkDir:          opts.Room.WorkDir,
		DataRoot:         opts.DataRoot,
		AllowedSkillDirs: opts.AllowedSkillDirs,
		Spill:            l.Spill,
	}

	batch, execErr := l.Executor.ExecuteBatch(ctx, toolexec.BatchRequest{
		Env:        env,
		RunID:      opts.RunID,
		Speaker:    speaker,
		Turn:       turn,
		Calls:      calls,
		Tools:      opts.Tools,
		Authorizer: opts.Authorizer,
		OnEvent:    opts.OnEvent,
	})
	result.Usage = result.Usage.Add(batch.ReviewUsage)
	result.ToolCalls += len(calls)

	resultBlocks := make([]core.ContentBlock, 0, len(batch.Results))
	for i, item := range batch.Results {
		if item.ApprovalResult != nil {
			_ = persistTrace(opts.Persist, opts.RunID, opts.Agent.ID, "approval", approvalTraceData(item))
		}
		if item.ToolName == "load_skill" && item.OK && i < len(calls) {
			if skillName := extractSkillName(calls[i].Arguments); skillName != "" {
				if !slices.Contains(result.LoadedSkills, skillName) {
					result.LoadedSkills = append(result.LoadedSkills, skillName)
				}
				_ = persistTrace(opts.Persist, opts.RunID, opts.Agent.ID, "skill_loaded", map[string]any{
					"skill": skillName,
				})
			}
		}
		if sub, ok := item.Data.(SubrunSummary); ok {
			_ = persistTrace(opts.Persist, opts.RunID, opts.Agent.ID, "subrun", map[string]any{
				"targetAgent": sub.TargetAgentID,
				"turns":       sub.Turns,
				"toolCalls":   sub.ToolCalls,
				"latencyMs":   sub.LatencyMS,
				"outcome":     sub.Outcome,
			})
		}
		resultBlocks = append(resultBlocks, core.ToolResultBlock(
			item.CallID,
			item.ToolName,
			item.Text,
			item.OK,
			item.ErrText,
			item.DurationMS,
			item.SpilledPath,
		))
	}

	toolRec := core.TranscriptRecord{
		Kind:    core.RecordMessage,
		At:      time.Now().UTC(),
		RunID:   opts.RunID,
		Turn:    turn,
		Role:    core.RoleTool,
		AgentID: opts.Agent.ID,
		Speaker: speaker,
		Blocks:  resultBlocks,
	}
	writtenTool, writeErr := persistRecord(opts.Persist, toolRec, false)
	if writeErr != nil {
		return writeErr
	}
	*activeRecords = append(*activeRecords, writtenTool)
	modelCtx.Append(writtenTool)
	return execErr
}

func (l RunLoop) summaryCaller(result *RunResult) modelctx.SummaryFunc {
	return func(ctx context.Context, req modelctx.SummaryRequest) (modelctx.SummaryResponse, error) {
		sumCtx, cancel := context.WithTimeout(ctx, summaryCallTimeout)
		defer cancel()
		resp, err := l.Model.Complete(sumCtx, ModelRequest{
			Model:        req.Model,
			SystemPrompt: req.SystemPrompt,
			Messages: []core.TranscriptRecord{{
				Kind:   core.RecordMessage,
				Role:   core.RoleUser,
				Blocks: []core.ContentBlock{core.TextBlock(req.UserPrompt)},
			}},
		})
		if result != nil {
			result.Usage = result.Usage.Add(resp.Usage)
		}
		if err != nil {
			return modelctx.SummaryResponse{}, err
		}
		return modelctx.SummaryResponse{
			Text:       resp.Text,
			StopReason: resp.StopReason,
			Usage:      resp.Usage,
		}, nil
	}
}

// passStreamFilter 在群聊接力首段缓冲前若干字节，避免 [PASS] 静默信号被提前流式外发。
type passStreamFilter struct {
	enabled bool
	flushed bool
	buf     strings.Builder
	emit    func(string)
}

func newPassStreamFilter(enabled bool, emit func(string)) *passStreamFilter {
	return &passStreamFilter{
		enabled: enabled,
		emit:    emit,
	}
}

func (f *passStreamFilter) Write(delta string) {
	if delta == "" {
		return
	}
	if !f.enabled || f.flushed {
		f.emit(delta)
		return
	}
	f.buf.WriteString(delta)
	trimmed := strings.TrimLeft(f.buf.String(), " \t\r\n")
	if trimmed == "" {
		return
	}
	upper := strings.ToUpper(trimmed)
	if len(upper) < len(passReplyToken) && strings.HasPrefix(passReplyToken, upper) {
		return
	}
	if strings.HasPrefix(upper, passReplyToken) && len(strings.TrimSpace(upper)) == len(passReplyToken) {
		return
	}
	f.Flush()
}

func (f *passStreamFilter) Flush() {
	if f.flushed || f.buf.Len() == 0 {
		return
	}
	f.flushed = true
	f.emit(f.buf.String())
	f.buf.Reset()
}

func buildAssistantRecord(
	opts RunOptions,
	speaker string,
	turn int,
	resp ModelResponse,
	skills []string,
) core.TranscriptRecord {
	var tokens *core.Usage
	if resp.Usage.HasUsage() {
		u := resp.Usage
		tokens = &u
	}
	blocks := resp.Blocks
	if len(blocks) == 0 && resp.Text != "" {
		blocks = []core.ContentBlock{core.TextBlock(resp.Text)}
	}
	return core.TranscriptRecord{
		Kind:           core.RecordMessage,
		At:             time.Now().UTC(),
		RunID:          opts.RunID,
		Turn:           turn,
		Role:           core.RoleAssistant,
		AgentID:        opts.Agent.ID,
		Speaker:        speaker,
		Origin:         opts.Origin,
		Model:          opts.Model.Ref(),
		ReasoningLevel: opts.Model.ReasoningLevel,
		StopReason:     resp.StopReason,
		LatencyMS:      resp.Timings.TotalMS,
		TTFTMS:         resp.Timings.TTFTMS,
		Tokens:         tokens,
		Skills:         slices.Clone(skills),
		Blocks:         blocks,
		ReasoningState: resp.ReasoningState,
	}
}

func buildRunEndRecord(opts RunOptions, result RunResult) core.TranscriptRecord {
	var tokens *core.Usage
	if result.Usage.HasUsage() {
		u := result.Usage
		tokens = &u
	}
	errText := ""
	if result.Err != nil {
		errText = result.Err.Error()
	}
	return core.TranscriptRecord{
		Kind:      core.RecordRunEnd,
		At:        time.Now().UTC(),
		RunID:     opts.RunID,
		AgentID:   opts.Agent.ID,
		Outcome:   result.Outcome,
		Turns:     result.Turns,
		ToolCalls: result.ToolCalls,
		LatencyMS: result.LatencyMS,
		Tokens:    tokens,
		ErrText:   errText,
	}
}

func extractToolCalls(blocks []core.ContentBlock) []toolexec.ToolCall {
	var calls []toolexec.ToolCall
	for _, blk := range blocks {
		if blk.Kind != core.BlockToolCall {
			continue
		}
		calls = append(calls, toolexec.ToolCall{
			ID:        blk.ToolCallID,
			Name:      blk.ToolName,
			Arguments: blk.ToolInput,
		})
	}
	return calls
}

func extractSkillName(raw json.RawMessage) string {
	var payload struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.Name)
}

func approvalTraceData(item toolexec.CallResult) map[string]any {
	data := map[string]any{
		"callId":   item.CallID,
		"tool":     item.ToolName,
		"decision": string(item.ApprovalResult.Outcome),
		"reason":   item.ApprovalResult.Reason,
		"waitMs":   item.ApprovalResult.WaitMS,
	}
	if item.ApprovalResult.ReviewVerdict != "" {
		data["verdict"] = string(item.ApprovalResult.ReviewVerdict)
	}
	if item.ApprovalResult.ReviewAttempts > 0 {
		data["reviewAttempts"] = item.ApprovalResult.ReviewAttempts
	}
	return data
}

func persistRecord(
	fn func(core.TranscriptRecord, bool) (core.TranscriptRecord, error),
	rec core.TranscriptRecord,
	sync bool,
) (core.TranscriptRecord, error) {
	if fn == nil {
		return rec, nil
	}
	return fn(rec, sync)
}

func persistTrace(
	fn func(core.TranscriptRecord, bool) (core.TranscriptRecord, error),
	runID string,
	agentID string,
	event string,
	data map[string]any,
) error {
	if fn == nil {
		return nil
	}
	_, err := fn(core.TranscriptRecord{
		Kind:       core.RecordTrace,
		At:         time.Now().UTC(),
		RunID:      runID,
		AgentID:    agentID,
		TraceEvent: event,
		TraceData:  data,
	}, false)
	return err
}

func emitEvent(fn func(core.StreamEvent), ev core.StreamEvent) {
	if fn != nil {
		fn(ev)
	}
}

func emitStatus(fn func(core.RoomStatus), st core.RoomStatus) {
	if fn != nil {
		fn(st)
	}
}

func makeReviewFunc(model ModelCaller) approval.ReviewFunc {
	if model == nil {
		return nil
	}
	return func(ctx context.Context, req approval.ReviewRequest) (approval.ReviewResponse, error) {
		resp, err := model.Complete(ctx, ModelRequest{
			Model:        req.Model,
			SystemPrompt: req.SystemPrompt,
			Messages: []core.TranscriptRecord{{
				Kind:   core.RecordMessage,
				Role:   core.RoleUser,
				Blocks: []core.ContentBlock{core.TextBlock(req.UserPrompt)},
			}},
			JSONSchema: req.JSONSchema,
		})
		if err != nil {
			return approval.ReviewResponse{}, err
		}
		return approval.ReviewResponse{
			Text:       resp.Text,
			StopReason: resp.StopReason,
			Usage:      resp.Usage,
		}, nil
	}
}
