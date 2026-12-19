package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	"praxis/internal/config"
	"praxis/internal/platform"
)

const (
	jobMaxTurns        = 20
	jobSummaryMaxRunes = 240
)

// JobDelivery 描述隔离定时任务执行完成后的投递载荷，供渠道层推送给主人或目标群。
type JobDelivery struct {
	Schedule  core.Schedule
	RunID     string
	AgentID   string
	Speaker   string
	Text      string
	Outcome   string
	TracePath string
	LatencyMS int64
	Usage     core.Usage
	Err       error
}

// JobDeliverFunc 在定时任务完成后执行外部推送（例如通过 QQ 主动发消息给主人）。
type JobDeliverFunc func(ctx context.Context, delivery JobDelivery) error

// JobOutcome 汇总单次隔离定时任务运行的轨迹文件路径、终态与最终输出。
type JobOutcome struct {
	RunID     string
	Outcome   string
	Text      string
	TracePath string
	LatencyMS int64
	Usage     core.Usage
}

// RunJob 在 c2c-main 邮箱之外独立执行定时任务：
// 1. 强制执行非交互式审批策略（readonly | allowlist | bypass），绝不阻塞在人工 ask；
// 2. 将完整轨迹一次性写出至 transcripts/jobs/<scheduleID>/<ts>_<runID>.jsonl（defer 关闭句柄）；
// 3. 触发外部推送回调，并向目标房间投递 1 条精简 job_summary 摘要（避免污染房间上下文）。
func (e *Engine) RunJob(
	ctx context.Context,
	schedule core.Schedule,
	deliver JobDeliverFunc,
) (JobOutcome, error) {
	snap := e.snapshot()
	agent := resolveJobAgent(snap, schedule.AgentID)
	model, err := e.resolveModel(snap, "", "", agent)
	if err != nil {
		return JobOutcome{}, err
	}

	workDir := ""
	dataRoot := ""
	var allowlist []string
	var turnTimeout time.Duration
	if snap != nil {
		workDir = snap.WorkDir
		dataRoot = snap.Root.Root
		allowlist = snap.Approval.Allowlist
		turnTimeout = snap.Rooms.TurnTimeout
	}

	jobMeta := core.RoomMeta{
		ID:      schedule.ID,
		Alias:   schedule.Name,
		Kind:    core.RoomJob,
		WorkDir: workDir,
		Members: []string{agent.ID},
	}

	extraNote := "You are executing an unattended scheduled task triggered automatically on time. " +
		"Do not assume interactive human approval is available. " +
		"Produce a concise, clear message ready to deliver directly."
	built, err := e.buildPrompt(ctx, PromptBuildRequest{
		Room:      jobMeta,
		Agent:     agent,
		WorkDir:   workDir,
		ExtraNote: extraNote,
	})
	if err != nil {
		return JobOutcome{}, err
	}

	policy := schedule.ApprovalPolicy
	if !policy.Valid() {
		if snap != nil && snap.Proactive.DefaultSchedulePolicy.Valid() {
			policy = snap.Proactive.DefaultSchedulePolicy
		} else {
			policy = core.ScheduleReadOnly
		}
	}
	authorizer := approval.NewScheduleAuthorizer(policy, allowlist)

	runID := platform.NewRunID()
	startedAt := time.Now().UTC()
	promptText := fmt.Sprintf("[Scheduled Task: %s]\n%s", schedule.Name, schedule.Prompt)

	var recorded []core.TranscriptRecord
	var nextSeq int64 = 1
	persistInMemory := func(rec core.TranscriptRecord, _ bool) (core.TranscriptRecord, error) {
		rec.Seq = nextSeq
		nextSeq++
		if rec.At.IsZero() {
			rec.At = time.Now().UTC()
		}
		recorded = append(recorded, rec)
		return rec, nil
	}

	initialUser, _ := persistInMemory(core.TranscriptRecord{
		Kind:         core.RecordMessage,
		At:           startedAt,
		RunID:        runID,
		Role:         core.RoleUser,
		Origin:       core.OriginProactive,
		ScheduleID:   schedule.ID,
		ScheduleName: schedule.Name,
		Blocks:       []core.ContentBlock{core.TextBlock(promptText)},
	}, false)

	toolSet := e.deps.Tools.SnapshotForAgent(agent, built.ExtraTools...)
	loop := RunLoop{
		Model:      e.deps.Model,
		Executor:   e.deps.Executor,
		Compressor: nil,
		Spill:      e.deps.Spill,
	}

	runRes := loop.Execute(ctx, []core.TranscriptRecord{initialUser}, RunOptions{
		Room:             jobMeta,
		Agent:            agent,
		Model:            model,
		SystemPrompt:     built.SystemPrompt,
		Tools:            toolSet,
		AllowedSkillDirs: built.AllowedSkillDirs,
		DataRoot:         dataRoot,
		UserInput:        promptText,
		Origin:           core.OriginProactive,
		RunID:            runID,
		MaxTurns:         jobMaxTurns,
		TurnTimeout:      turnTimeout,
		DisableCompact:   true,
		Authorizer:       authorizer,
		Persist:          persistInMemory,
	})

	tracePath := ""
	if e.deps.Transcripts != nil {
		path, writeErr := e.deps.Transcripts.WriteJobRecords(
			schedule.ID,
			schedule.Name,
			runID,
			workDir,
			startedAt,
			recorded,
		)
		if writeErr != nil {
			slog.Warn(
				"write isolated job trace failed",
				"scheduleId", schedule.ID,
				"runId", runID,
				"error", writeErr,
			)
		} else {
			tracePath = path
		}
	}

	if deliver != nil {
		delivery := JobDelivery{
			Schedule:  schedule,
			RunID:     runID,
			AgentID:   agent.ID,
			Speaker:   runRes.Speaker,
			Text:      runRes.FinalText,
			Outcome:   runRes.Outcome,
			TracePath: tracePath,
			LatencyMS: runRes.LatencyMS,
			Usage:     runRes.Usage,
			Err:       runRes.Err,
		}
		if deliverErr := deliver(ctx, delivery); deliverErr != nil {
			slog.Warn(
				"deliver scheduled job output failed",
				"scheduleId", schedule.ID,
				"runId", runID,
				"error", deliverErr,
			)
		}
	}

	targetRoom := strings.TrimSpace(schedule.TargetRoomID)
	if targetRoom == "" {
		targetRoom = core.DefaultC2CRoomID
	}
	summaryLine := formatJobSummaryLine(schedule.Name, runRes.Outcome, runRes.FinalText, runRes.Err)
	if sumErr := e.DeliverJobSummary(context.Background(), targetRoom, JobSummaryDelivery{
		ScheduleID:   schedule.ID,
		ScheduleName: schedule.Name,
		RunID:        runID,
		AgentID:      agent.ID,
		Outcome:      runRes.Outcome,
		SummaryLine:  summaryLine,
		LatencyMS:    runRes.LatencyMS,
	}); sumErr != nil {
		slog.Warn(
			"enqueue job summary into target room failed",
			"scheduleId", schedule.ID,
			"targetRoom", targetRoom,
			"error", sumErr,
		)
	}

	return JobOutcome{
		RunID:     runID,
		Outcome:   runRes.Outcome,
		Text:      runRes.FinalText,
		TracePath: tracePath,
		LatencyMS: runRes.LatencyMS,
		Usage:     runRes.Usage,
	}, runRes.Err
}

func resolveJobAgent(snap *config.Snapshot, agentID string) core.AgentDefinition {
	if snap == nil {
		return core.AgentDefinition{
			ID:   core.AgentPrimaryID,
			Name: core.AgentPrimaryID,
		}
	}
	if id := strings.TrimSpace(agentID); id != "" {
		if def, ok := snap.Agents.Get(id); ok {
			return def
		}
	}
	if primary := snap.Agents.Primary(); primary.ID != "" {
		return primary
	}
	if all := snap.Agents.All(); len(all) > 0 {
		return all[0]
	}
	return core.AgentDefinition{
		ID:   core.AgentPrimaryID,
		Name: core.AgentPrimaryID,
	}
}

func formatJobSummaryLine(name, outcome, text string, err error) string {
	body := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if body == "" && err != nil {
		body = core.UserMessageOf(err)
	}
	if body == "" {
		body = outcome
	}
	return fmt.Sprintf(
		"[Scheduled job %q (%s)]: %s",
		name,
		outcome,
		truncateRunes(body, jobSummaryMaxRunes),
	)
}
