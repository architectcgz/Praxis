package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	toolNameAskAgent = "ask_agent"
	askAgentMaxTurns = 8
	askAgentTimeout  = 90 * time.Second
)

// SubrunSummary 携带同步只读 ask_agent 子调用的精简遥测摘要，由外层 RunLoop 写入父房间的 subrun trace。
type SubrunSummary struct {
	TargetAgentID string
	Turns         int
	ToolCalls     int
	LatencyMS     int64
	Outcome       string
}

type askAgentArgs struct {
	AgentID string `json:"agentId"`
	Task    string `json:"task"`
}

var askAgentSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"agentId": {
			"type": "string",
			"description": "Target agent ID, display name, or alias to consult."
		},
		"task": {
			"type": "string",
			"description": "Concise self-contained question or read-only analysis task for the target agent."
		}
	},
	"required": ["agentId", "task"],
	"additionalProperties": false
}`)

// NewAskAgentTool 构造轻量级同步内存只读协作工具 ask_agent(agentId, task)。
// 子调用仅暴露目标智能体的只读免审批工具、严禁递归调用自身、绝不创建独立 JSONL 文件或占用额外 FD。
func NewAskAgentTool(eng *Engine) toolcore.Tool {
	return toolcore.Function[askAgentArgs]{
		Name: toolNameAskAgent,
		Description: "Consult another configured specialist agent synchronously for read-only analysis or advice " +
			"without mutating files or running commands.",
		InputSchema:  askAgentSchema,
		ReadOnly:     true,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args askAgentArgs) (askAgentArgs, error) {
			args.AgentID = strings.TrimSpace(args.AgentID)
			args.Task = strings.TrimSpace(args.Task)
			if args.AgentID == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"缺少目标智能体标识。",
					errors.New("agentId is required"),
				)
			}
			if args.Task == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"缺少协作任务说明。",
					errors.New("task is required"),
				)
			}
			snap := eng.snapshot()
			if snap == nil {
				return args, core.NewError(core.ErrInternal, "配置快照未就绪。", errors.New("config snapshot is nil"))
			}
			target, ok := snap.Agents.Get(args.AgentID)
			if !ok {
				target, ok = snap.Agents.MatchNameOrAlias(args.AgentID)
			}
			if !ok {
				return args, core.NewError(
					core.ErrNotFound,
					fmt.Sprintf("未找到名为 %q 的智能体。", args.AgentID),
					fmt.Errorf("agent %q not found", args.AgentID),
				)
			}
			if target.ID == env.AgentID {
				return args, core.NewError(
					core.ErrInvalidInput,
					"智能体不能通过 ask_agent 递归调用自身。",
					errors.New("agent cannot recursively consult itself"),
				)
			}
			args.AgentID = target.ID
			return args, nil
		},
		DescribeCall: func(args askAgentArgs, _ toolcore.Environment) (string, string) {
			return fmt.Sprintf("ask_agent(%s)", args.AgentID), truncateRunes(args.Task, 120)
		},
		Execute: func(ctx context.Context, env toolcore.Environment, args askAgentArgs) (toolcore.ToolResult, error) {
			return eng.executeAskAgent(ctx, env, args)
		},
	}
}

func (e *Engine) executeAskAgent(
	ctx context.Context,
	env toolcore.Environment,
	args askAgentArgs,
) (toolcore.ToolResult, error) {
	snap := e.snapshot()
	if snap == nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"配置快照未就绪。",
			errors.New("config snapshot is nil"),
		)
	}
	target, ok := snap.Agents.Get(args.AgentID)
	if !ok {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrNotFound,
			"目标智能体不存在。",
			fmt.Errorf("agent %q not found", args.AgentID),
		)
	}
	model, err := e.resolveModel(snap, "", "", target)
	if err != nil {
		return toolcore.ToolResult{}, err
	}

	subRoom := core.RoomMeta{
		ID:      env.RoomID,
		Kind:    env.RoomKind,
		WorkDir: env.WorkDir,
		Members: []string{target.ID},
	}
	built, err := e.buildPrompt(ctx, PromptBuildRequest{
		Room:    subRoom,
		Agent:   target,
		WorkDir: env.WorkDir,
		ExtraNote: "You are answering a synchronous read-only consultation from a peer agent. " +
			"Stay concise and factual.",
	})
	if err != nil {
		return toolcore.ToolResult{}, err
	}

	readOnlyTools := filterReadOnlySubrunTools(e.deps.Tools.SnapshotForAgent(target, built.ExtraTools...))
	subCtx, cancel := context.WithTimeout(ctx, askAgentTimeout)
	defer cancel()

	var nextSeq int64 = 1
	persistMem := func(rec core.TranscriptRecord, _ bool) (core.TranscriptRecord, error) {
		rec.Seq = nextSeq
		nextSeq++
		return rec, nil
	}

	runID := platform.NewRunID()
	initialUser, _ := persistMem(core.TranscriptRecord{
		Kind:   core.RecordMessage,
		At:     time.Now().UTC(),
		RunID:  runID,
		Role:   core.RoleUser,
		Origin: core.OriginHandoff,
		Blocks: []core.ContentBlock{core.TextBlock(args.Task)},
	}, false)

	loop := RunLoop{
		Model:      e.deps.Model,
		Executor:   e.deps.Executor,
		Compressor: nil,
		Spill:      e.deps.Spill,
	}
	runRes := loop.Execute(subCtx, []core.TranscriptRecord{initialUser}, RunOptions{
		Room:             subRoom,
		Agent:            target,
		Model:            model,
		SystemPrompt:     built.SystemPrompt,
		Tools:            readOnlyTools,
		AllowedSkillDirs: built.AllowedSkillDirs,
		DataRoot:         env.DataRoot,
		UserInput:        args.Task,
		Origin:           core.OriginHandoff,
		RunID:            runID,
		MaxTurns:         askAgentMaxTurns,
		DisableCompact:   true,
		Authorizer:       approval.NewScheduleAuthorizer(core.ScheduleReadOnly, nil),
		Persist:          persistMem,
	})

	summary := SubrunSummary{
		TargetAgentID: target.ID,
		Turns:         runRes.Turns,
		ToolCalls:     runRes.ToolCalls,
		LatencyMS:     runRes.LatencyMS,
		Outcome:       runRes.Outcome,
	}
	if runRes.Err != nil {
		return toolcore.ToolResult{
			Text: runRes.FinalText,
			Data: summary,
		}, runRes.Err
	}
	return toolcore.ToolResult{
		Text: runRes.FinalText,
		Data: summary,
	}, nil
}

func filterReadOnlySubrunTools(base *toolcore.ToolSet) *toolcore.ToolSet {
	if base == nil {
		return toolcore.NewRegistry(nil).SnapshotForAgent(core.AgentDefinition{})
	}
	var allowed []toolcore.Tool
	for _, t := range base.Tools() {
		if t.Definition().Name == toolNameAskAgent {
			continue
		}
		if toolcore.IsReadOnly(t) && !toolcore.RequiresApproval(t) {
			allowed = append(allowed, t)
		}
	}
	return toolcore.NewRegistry(allowed).SnapshotForAgent(core.AgentDefinition{})
}
