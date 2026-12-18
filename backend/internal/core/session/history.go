package session

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"praxis/core"
	"praxis/internal/storage/history"
)

// ReadHistoryPage 读取已打开会话指定名册成员的展示历史分页：
// 仅对名册内历史子代理按需懒打开，拒绝未登记文件及大小写别名；
// 调用方（SDK）须持有 Acquire 短操作资格以覆盖从懒打开到读取结束的整个区间。
func (s *Session) ReadHistoryPage(
	ctx context.Context,
	agentID string,
	before *int64,
	limit int,
) (core.HistoryPage, error) {
	isPrimary, ok := s.rosterMember(agentID)
	if !ok {
		return core.HistoryPage{}, core.NewError(
			core.ErrNotFound,
			map[string]any{core.ErrParamResource: "agent"},
			fmt.Errorf("agent %s is not in session %s roster", agentID, s.id),
		)
	}
	if !isPrimary {
		if err := s.log.OpenAgentLogFile(ctx, agentID); err != nil {
			return core.HistoryPage{}, err
		}
	}
	page, err := s.log.ReadBackward(ctx, agentID, before, limit)
	if err != nil {
		return core.HistoryPage{}, err
	}
	return visiblePage(page), nil
}

// ReadContextHistory 回扫已注册运行中 Agent 的活跃模型上下文历史（含最近 summary 与 retainedOffsets），
// 保留同源续传状态，不对已注册运行中的 Agent 重复做名册校验。
func (s *Session) ReadContextHistory(ctx context.Context, agentID string) ([]core.HistoryEntry, error) {
	return s.log.ReadContextHistory(ctx, agentID)
}

// AppendHistory 追加普通业务历史事实，写入成功后回填物理偏移、标记已有历史并发射 history_appended。
// 返回保留完整内容（含 reasoning_state）与真实 Offset 的条目供当前 Run 继续构建上下文。
func (s *Session) AppendHistory(
	ctx context.Context,
	agent *Agent,
	runID string,
	entry core.HistoryEntry,
) (core.HistoryEntry, error) {
	offset, err := s.log.Append(ctx, agent.ID(), agent.Header(), entry)
	if err != nil {
		return core.HistoryEntry{}, err
	}
	entry.Offset = offset
	agent.markHasHistory()
	s.emitHistory(agent.ID(), runID, entry)
	return entry, nil
}

// AppendHistoryAndSync 同步刷盘关键历史事实（主用户输入、终态 run_summary），
// 仅在刷盘成功后回填偏移、标记已有历史并发射 history_appended；失败时不发布事件。
func (s *Session) AppendHistoryAndSync(
	ctx context.Context,
	agent *Agent,
	runID string,
	entry core.HistoryEntry,
) (core.HistoryEntry, error) {
	offset, err := s.log.AppendAndSync(ctx, agent.ID(), agent.Header(), entry)
	if err != nil {
		return core.HistoryEntry{}, err
	}
	entry.Offset = offset
	agent.markHasHistory()
	s.emitHistory(agent.ID(), runID, entry)
	return entry, nil
}

// AppendProactiveExchangeAndSync 将主动关怀产生的消息与完整结算边界写入主对话历史，
// 确保后续对话上下文连贯、满足各模型首条 user 消息约束且重启恢复不误判为异常中断。
func (s *Session) AppendProactiveExchangeAndSync(
	ctx context.Context,
	prompt string,
	reply string,
	model core.ModelChoice,
	usage core.Usage,
	durationMS int64,
) error {
	now := time.Now().UTC()
	userEntry := core.NewMessageEntry(now, core.Message{
		Role:    core.MessageRoleUser,
		Content: []core.ContentBlock{core.NewTextBlock(prompt)},
	})
	assistantMsg := core.Message{
		Role:       core.MessageRoleAssistant,
		Content:    []core.ContentBlock{core.NewTextBlock(reply)},
		Model:      &model,
		StopReason: core.StopReasonCompleted,
	}
	if usage.Reported() {
		assistantMsg.Usage = &usage
	}
	assistantEntry := core.NewMessageEntry(now, assistantMsg)

	var runStats core.RunStats
	runStats.Turns = 1
	runStats.ModelRequests = 1
	if usage.Reported() {
		runStats.Usage.Add(usage)
	}
	summary := core.RunSummary{
		Outcome:    core.RunOutcomeCompleted,
		DurationMS: durationMS,
		Run:        runStats,
	}
	summaryEntry := core.NewRunSummaryEntry(now, summary)

	if _, err := s.AppendHistory(ctx, s.primary, "", userEntry); err != nil {
		return err
	}
	if _, err := s.AppendHistory(ctx, s.primary, "", assistantEntry); err != nil {
		return err
	}
	if _, err := s.AppendHistoryAndSync(ctx, s.primary, "", summaryEntry); err != nil {
		return err
	}
	totals := s.primary.Totals()
	totals.AddRun(runStats)
	s.primary.RecordSettlement(core.RunOutcomeCompleted, totals)
	return nil
}

func (s *Session) emitHistory(agentID, runID string, entry core.HistoryEntry) {
	s.emit(core.Event{
		Source: core.EventSource{
			SessionID: s.id,
			AgentID:   agentID,
			RunID:     runID,
		},
		Payload: core.HistoryAppended{
			Entries: []core.HistoryEntry{entry.WithoutReasoningState()},
		},
	})
}

func visiblePage(page core.HistoryPage) core.HistoryPage {
	entries := make([]core.HistoryEntry, len(page.Entries))
	for i, entry := range page.Entries {
		entries[i] = entry.WithoutReasoningState()
	}
	page.Entries = entries
	return page
}

// recoverUnfinished 在冷开独占历史句柄期间逐 Agent 补齐未闭合片段与中断汇总；
// 补写结果仅通过冷开快照交付，不重放运行期实时事件。
func recoverUnfinished(ctx context.Context, mainID string, loaded *history.LoadedSession) error {
	if loaded.MainUnfinished != nil {
		summary, totals, err := settleInterrupted(ctx, loaded.Log, mainID, loaded.MainUnfinished)
		if err != nil {
			return err
		}
		loaded.MainLastOutcome = summary.Outcome
		loaded.MainTotals = totals
		// 补写后的首屏边界可能跨过工具对，交由存储层重新对齐分页游标。
		loaded.MainFirstPage, err = loaded.Log.ReadBackward(ctx, mainID, nil, history.DefaultFirstPageLimit)
		if err != nil {
			return err
		}
	}
	for i := range loaded.Subagents {
		probe := &loaded.Subagents[i]
		if probe.Unfinished == nil {
			continue
		}
		summary, totals, err := settleInterrupted(ctx, loaded.Log, probe.AgentID, probe.Unfinished)
		if err != nil {
			return err
		}
		probe.HasHistory = true
		probe.LastOutcome = summary.Outcome
		probe.Totals = totals
	}
	return nil
}

func settleInterrupted(
	ctx context.Context,
	log *history.SessionLog,
	agentID string,
	unfinished *history.UnfinishedRun,
) (core.RunSummary, core.AgentTotals, error) {
	stats, lastMessage := unfinishedStats(unfinished.Entries)
	total := unfinished.PrevTotal
	total.AddRun(stats)
	// 崩溃时刻未知，不将离线时间计入本次执行耗时。
	summary := core.RunSummary{
		Outcome: core.RunOutcomeInterrupted,
		Error:   new(core.Failure{Code: string(core.ErrExecutionInterrupted)}),
		Run:     stats,
	}
	at := time.Now().UTC()
	batch := make([]core.HistoryEntry, 0, 2)
	if receipts := interruptedReceipts(lastMessage); len(receipts) > 0 {
		batch = append(batch, core.NewMessageEntry(at, core.Message{
			Role:    core.MessageRoleTool,
			Content: receipts,
		}))
	}
	batch = append(batch, core.NewRunSummaryEntry(at, summary))
	if _, err := log.AppendBatchAndSync(ctx, agentID, batch); err != nil {
		return core.RunSummary{}, core.AgentTotals{}, err
	}
	slog.Info("recovered interrupted run", "agentId", agentID, "appended", len(batch))
	return summary, total, nil
}

// unfinishedStats 统计未闭合片段中可确认的轮次、模型请求数、工具步数与已上报用量；
// 末尾失败尝试与摘要不遮盖该片段中的最后一条 message。
func unfinishedStats(entries []core.HistoryEntry) (core.RunStats, *core.Message) {
	var stats core.RunStats
	var last *core.Message
	for _, entry := range entries {
		switch entry.Kind {
		case core.HistoryKindMessage:
			last = entry.Message
			if last.Role != core.MessageRoleAssistant {
				continue
			}
			stats.Turns++
			stats.ModelRequests++
			if last.Usage != nil {
				stats.Usage.Add(*last.Usage)
			}
			for _, block := range last.Content {
				if block.Kind == core.ContentBlockToolCall {
					stats.ToolCalls++
				}
			}
		case core.HistoryKindSummary:
			stats.ModelRequests++
			if entry.Summary.Usage != nil {
				stats.Usage.Add(*entry.Summary.Usage)
			}
		case core.HistoryKindError, core.HistoryKindInterrupted:
			stats.ModelRequests++
		}
	}
	return stats, last
}

func interruptedReceipts(last *core.Message) []core.ContentBlock {
	if last == nil || last.Role != core.MessageRoleAssistant {
		return nil
	}
	var receipts []core.ContentBlock
	for _, block := range last.Content {
		if block.Kind != core.ContentBlockToolCall {
			continue
		}
		failure := new(core.Failure{
			Code:   string(core.ErrToolInterrupted),
			Params: map[string]any{core.ErrParamReason: string(core.ToolInterruptInterrupted)},
		})
		receipts = append(receipts, core.NewToolResultBlock(block.CallID, block.Name, "", failure, nil, nil))
	}
	return receipts
}
