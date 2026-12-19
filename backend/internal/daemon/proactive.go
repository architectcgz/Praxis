package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/core/run"
	"praxis/internal/platform"
	"praxis/internal/proactive"
	"praxis/internal/provider"
)

const (
	heartbeatNoReplyToken = "[NO_REPLY]"
	heartbeatTimeout      = 90 * time.Second
	heartbeatRecentLimit  = 12
)

// ExecuteScheduled 在主工作队列中串行执行到点的定时提醒或周期任务，并将结果主动推送给主人。
func (s *Service) ExecuteScheduled(ctx context.Context, job proactive.Schedule) error {
	s.mu.Lock()
	ownerID := s.ownerID
	s.mu.Unlock()
	if ownerID == "" {
		slog.Info("skipping scheduled job because owner is not bound yet", "schedule", job.Name)
		return nil
	}

	slog.Info("scheduled task triggered", "id", job.ID, "name", job.Name)
	done := make(chan error, 1)
	s.enqueueWork(queuedWork{
		kind:     workScheduled,
		targetID: ownerID,
		prompt:   fmt.Sprintf("[Scheduled Task: %s]\n%s", job.Name, job.Prompt),
		extraSystem: "You are executing a scheduled reminder or recurring task triggered automatically on time. " +
			"Use tools if the task requires fetching live information or checking files, " +
			"then produce a clear, friendly message ready to push directly to the user.",
		done: done,
	})

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ExecuteHeartbeat 在空闲且非免打扰时段执行单次轻量关怀判定：
// 返回 [NO_REPLY] 时静默结束且不写入主对话历史；决定开口时主动推送并同步写入主对话历史以保持上下文连贯。
func (s *Service) ExecuteHeartbeat(ctx context.Context) (bool, error) {
	s.mu.Lock()
	ownerID := s.ownerID
	sess := s.activeSess
	modelChoice := s.currentModel
	busy := s.workerRunning
	s.mu.Unlock()

	if ownerID == "" || sess == nil || busy ||
		s.rt.Coordinator.SessionStatus(sess.ID()) != run.SessionIdle ||
		modelChoice.ProviderID == "" || modelChoice.ModelID == "" {
		return false, nil
	}
	modelCfg, err := s.rt.Config.Catalog.Get(modelChoice)
	if err != nil {
		return false, nil
	}

	release, err := sess.Acquire()
	if err != nil {
		return false, nil
	}
	defer release()

	entries, err := sess.ReadContextHistory(ctx, sess.Primary().ID())
	if err != nil {
		return false, err
	}
	recent := tailDialogueSnippet(entries, heartbeatRecentLimit)

	loc := s.rt.Config.Settings.Proactive.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)

	var promptBuilder strings.Builder
	fmt.Fprintf(&promptBuilder, "Current local time: %s (%s)\n", now.Format("2006-01-02 15:04"), now.Weekday().String())
	if recent != "" {
		promptBuilder.WriteString("\nRecent conversation excerpt:\n")
		promptBuilder.WriteString(recent)
		promptBuilder.WriteString("\n")
	}
	if schedules, err := s.rt.Proactive.List(ctx); err == nil && len(schedules) > 0 {
		promptBuilder.WriteString("\nUpcoming schedules:\n")
		for _, item := range schedules {
			if item.Enabled && !item.NextRunAt.IsZero() {
				when := item.NextRunAt.In(loc).Format("2006-01-02 15:04")
				fmt.Fprintf(&promptBuilder, "- %s at %s\n", item.Name, when)
			}
		}
	}
	promptBuilder.WriteString(
		"\nDecide whether to proactively send a brief, warm, genuinely relevant check-in message right now.",
	)

	sysPrompt := s.buildSystemPrompt(sess.WorkDir()) + "\n\n## Proactive Check-In Rules\n" +
		"- You are quietly checking whether there is a thoughtful, natural reason to message the user right now " +
		"(e.g., following up on something they mentioned earlier, a gentle greeting after a long gap, " +
		"or checking in on an ongoing task).\n" +
		"- Only send a message if it feels warm, specific, and genuinely welcome. " +
		"Keep it short (1-3 natural sentences) in the user's language.\n" +
		"- If there is nothing meaningful to say or reaching out right now would feel forced or repetitive, " +
		"respond with EXACTLY: [NO_REPLY]\n"

	hbCtx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()

	span := platform.StartSpan()
	resp, err := s.rt.ModelClient.Complete(hbCtx, provider.Request{
		Model:        modelCfg,
		SystemPrompt: sysPrompt,
		Messages: []core.HistoryEntry{
			core.NewMessageEntry(now.UTC(), core.Message{
				Role:    core.MessageRoleUser,
				Content: []core.ContentBlock{core.NewTextBlock(promptBuilder.String())},
			}),
		},
	})
	timing := span.End()
	if err != nil {
		return false, err
	}

	reply := strings.TrimSpace(resp.Text)
	if reply == "" || strings.Contains(reply, heartbeatNoReplyToken) {
		slog.Info("proactive heartbeat stayed silent")
		return false, nil
	}

	// 二次确认期间没有被主人新消息或主动压缩抢占，避免并发撞车。
	s.mu.Lock()
	stillIdle := !s.closing && !s.workerRunning && s.activeSess == sess
	s.mu.Unlock()
	if !stillIdle || s.rt.Coordinator.SessionStatus(sess.ID()) != run.SessionIdle {
		return false, nil
	}

	if err := s.sendText(ctx, ownerID, reply, ""); err != nil {
		return false, err
	}

	marker := fmt.Sprintf("[Proactive check-in at %s]", now.Format("2006-01-02 15:04"))
	if err := sess.AppendProactiveExchangeAndSync(
		context.Background(),
		marker,
		reply,
		modelChoice,
		resp.Usage,
		timing.DurationMS,
	); err != nil {
		slog.Warn("append proactive outreach to history failed", "error", err)
	}
	slog.Info("proactive heartbeat message sent", "chars", len([]rune(reply)))
	return true, nil
}

func tailDialogueSnippet(entries []core.HistoryEntry, maxMessages int) string {
	type line struct {
		role string
		text string
	}
	var lines []line
	for _, entry := range entries {
		if entry.Kind != core.HistoryKindMessage || entry.Message == nil {
			continue
		}
		if entry.Message.Role != core.MessageRoleUser && entry.Message.Role != core.MessageRoleAssistant {
			continue
		}
		var sb strings.Builder
		for _, block := range entry.Message.Content {
			if block.Kind == core.ContentBlockText {
				sb.WriteString(block.Text)
			}
		}
		text := strings.TrimSpace(sb.String())
		if text == "" {
			continue
		}
		text = truncateRunes(text, 180)
		lines = append(lines, line{
			role: string(entry.Message.Role),
			text: text,
		})
	}
	if len(lines) > maxMessages {
		lines = lines[len(lines)-maxMessages:]
	}
	var sb strings.Builder
	for _, item := range lines {
		fmt.Fprintf(&sb, "%s: %s\n", item.role, item.text)
	}
	return strings.TrimSpace(sb.String())
}
