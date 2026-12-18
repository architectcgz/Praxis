package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/core/run"
	"praxis/internal/core/run/approval"
	"praxis/internal/platform"
)

func (s *Service) tryHandleApprovalReply(msg channel.InboundMessage, text string) bool {
	approved, matched := parseApprovalReply(text)
	if !matched {
		return false
	}

	s.mu.Lock()
	track := s.activeTrack
	s.mu.Unlock()
	if track == nil {
		return false
	}

	track.mu.Lock()
	pending := track.pending
	track.mu.Unlock()
	if pending == nil {
		return false
	}

	err := s.rt.Coordinator.ResolveApproval(context.Background(), approval.Decision{
		SessionID: pending.sessionID,
		AgentID:   pending.agentID,
		RunID:     pending.runID,
		CallID:    pending.callID,
		Approved:  approved,
	})
	if err != nil {
		return false
	}

	reply := fmt.Sprintf("已拒绝执行 %s。", pending.toolName)
	if approved {
		reply = fmt.Sprintf("已放行 %s，继续执行。", pending.toolName)
	}
	s.launchBG(func(ctx context.Context) {
		_ = s.sendText(ctx, replyTargetOf(msg), reply, msg.ReplyAnchor)
	})
	return true
}

func parseApprovalReply(text string) (approved bool, matched bool) {
	norm := strings.ToLower(strings.TrimSpace(text))
	switch norm {
	case "同意", "批准", "允许", "确认", "好", "好的", "y", "yes", "ok", "/approve":
		return true, true
	case "拒绝", "不同意", "取消", "不", "不要", "n", "no", "/deny":
		return false, true
	default:
		return false, false
	}
}

func (s *Service) handleCommand(ctx context.Context, msg channel.InboundMessage, raw string) {
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return
	}
	cmd := strings.ToLower(parts[0])
	arg := strings.TrimSpace(strings.TrimPrefix(raw, parts[0]))

	var reply string
	switch cmd {
	case "/help":
		reply = commandHelpText()
	case "/stop":
		reply = s.cmdStop(ctx)
	case "/new":
		reply = s.cmdNewSession(ctx)
	case "/cd":
		reply = s.cmdChangeDir(ctx, arg)
	case "/model":
		reply = s.cmdModel(ctx, parts[1:])
	case "/mode":
		reply = s.cmdApprovalMode(ctx, arg)
	case "/compact":
		reply = s.cmdCompact(ctx, arg)
	case "/schedules":
		reply = s.cmdSchedules(ctx)
	case "/bindgroup":
		reply = s.cmdBindGroup()
	case "/status":
		reply = s.cmdStatus(ctx)
	default:
		reply = fmt.Sprintf("未知指令 %s，发送 /help 查看可用指令。", cmd)
	}

	_ = s.sendText(ctx, replyTargetOf(msg), reply, msg.ReplyAnchor)
}

func (s *Service) cmdBindGroup() string {
	code, err := generatePairingCode()
	if err != nil {
		return "生成群绑定码失败，请稍后重试。"
	}
	s.mu.Lock()
	s.groupBindCode = code
	s.groupBindExpiry = time.Now().Add(groupBindCodeTTL)
	s.mu.Unlock()
	return fmt.Sprintf("请在你的群里 @我 并发送：/bindgroup %s（5 分钟内有效，绑定后本群仅响应你本人的 @ 消息）。", code)
}

func commandHelpText() string {
	return strings.TrimSpace(`可用快捷指令：
/stop - 立即中止当前正在执行的任务
/new - 开启新的对话段（长期记忆保持不变）
/cd [路径] - 查看或切换当前工作目录
/model [provider/model [推理档位]] - 查看或切换模型
/mode [ask|auto|bypass] - 查看或切换高危工具审批策略
/compact [关注点] - 手动压缩当前对话上下文
/schedules - 查看所有定时提醒与周期任务
/bindgroup - 生成一次性群绑定码，允许你本人在群里 @我
/status - 查看运行状态、模型与用量统计
/help - 显示本帮助`)
}

func (s *Service) cmdStop(ctx context.Context) string {
	s.mu.Lock()
	track := s.activeTrack
	s.mu.Unlock()
	if track == nil {
		return "当前没有正在运行的任务。"
	}
	track.mu.Lock()
	runID := track.runID
	sessID := track.sessionID
	agentID := track.agentID
	track.mu.Unlock()
	if runID == "" {
		return "当前没有可中止的任务。"
	}
	if err := s.rt.Coordinator.StopRun(ctx, sessID, agentID, runID); err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return "任务已经结束。"
		}
		return "停止任务失败，请稍后重试。"
	}
	return "已发送停止信号。"
}

func (s *Service) cmdNewSession(ctx context.Context) string {
	s.mu.Lock()
	if s.workerRunning || s.activeTrack != nil {
		s.mu.Unlock()
		return "当前有任务正在执行，请先等它结束或发送 /stop 后再开启新对话段。"
	}
	oldSess := s.activeSess
	s.mu.Unlock()

	workDir := s.rt.Config.Settings.WorkDir
	var mode *core.ApprovalMode
	if oldSess != nil {
		workDir = oldSess.WorkDir()
		cur := oldSess.ApprovalMode()
		if cur != s.rt.Config.Settings.ApprovalMode {
			mode = &cur
		}
		if err := oldSess.Close(ctx, nil); err != nil {
			return "关闭当前对话失败，请稍后重试。"
		}
		_ = s.rt.Database.ArchiveSession(ctx, oldSess.ID(), time.Now().UTC())
	}

	nextSess, err := s.createAndOpenSession(ctx, workDir, mode)
	if err != nil {
		return "创建新对话段失败，请查看运行日志。"
	}
	s.mu.Lock()
	s.activeSess = nextSess
	s.mu.Unlock()
	return fmt.Sprintf("已开启新对话段（工作目录保持 %s，长期记忆完整保留）。", workDir)
}

func (s *Service) cmdChangeDir(ctx context.Context, rawPath string) string {
	s.mu.Lock()
	sess := s.activeSess
	s.mu.Unlock()
	if sess == nil {
		return "当前没有活跃会话。"
	}
	if rawPath == "" {
		return fmt.Sprintf("当前工作目录：%s", sess.WorkDir())
	}
	normalized, err := platform.NormalizePath(sess.WorkDir(), rawPath)
	if err != nil {
		return "目录路径格式不合法。"
	}
	info, err := os.Stat(normalized)
	if err != nil || !info.IsDir() {
		return fmt.Sprintf("目录不存在或不可访问：%s", normalized)
	}
	if err := sess.SetWorkDir(ctx, normalized, func(saveCtx context.Context) error {
		return s.rt.Database.SetWorkDir(saveCtx, sess.ID(), normalized, time.Now().UTC())
	}); err != nil {
		return "切换工作目录失败。"
	}
	return fmt.Sprintf("当前工作目录已切换为：%s", normalized)
}

func (s *Service) cmdModel(ctx context.Context, args []string) string {
	options := s.rt.Config.Catalog.ListModels()
	if len(options) == 0 {
		return fmt.Sprintf("尚未配置任何模型，请先编辑 %s 和 %s。", s.rt.Root.ModelsFile, s.rt.Root.AuthFile)
	}

	if len(args) == 0 {
		s.mu.Lock()
		cur := s.currentModel
		s.mu.Unlock()

		var sb strings.Builder
		sb.WriteString("可用模型列表（发送 /model provider/modelId [推理档位] 切换）：\n")
		for _, opt := range options {
			mark := "  "
			if opt.ProviderID == cur.ProviderID && opt.ModelID == cur.ModelID {
				mark = "* "
			}
			line := fmt.Sprintf("%s%s/%s", mark, opt.ProviderID, opt.ModelID)
			if len(opt.ReasoningLevels) > 0 {
				line += fmt.Sprintf(" (推理: %s)", strings.Join(opt.ReasoningLevels, "/"))
			}
			sb.WriteString(line + "\n")
		}
		return strings.TrimSpace(sb.String())
	}

	choice, ok := parseModelSpec(strings.Join(args, " "))
	if !ok {
		return "格式应为：/model providerId/modelId [reasoningLevel]"
	}
	if _, err := s.rt.Config.Catalog.Get(choice); err != nil {
		return "未找到该模型或推理档位，请发送 /model 查看可用列表。"
	}
	s.mu.Lock()
	s.currentModel = choice
	s.mu.Unlock()
	_ = s.rt.Database.SetDaemonState(ctx, stateKeyActiveModel, formatModelSpec(choice))

	if choice.ReasoningLevel != "" {
		return fmt.Sprintf("已切换模型为 %s/%s（推理档位：%s）。", choice.ProviderID, choice.ModelID, choice.ReasoningLevel)
	}
	return fmt.Sprintf("已切换模型为 %s/%s。", choice.ProviderID, choice.ModelID)
}

func (s *Service) cmdApprovalMode(ctx context.Context, arg string) string {
	s.mu.Lock()
	sess := s.activeSess
	s.mu.Unlock()
	if sess == nil {
		return "当前没有活跃会话。"
	}
	if arg == "" {
		return fmt.Sprintf("当前高危工具审批模式：%s（可选 ask / auto / bypass）。", sess.ApprovalMode())
	}
	mode := core.ApprovalMode(strings.ToLower(strings.TrimSpace(arg)))
	if !mode.Valid() {
		return "审批模式仅支持 ask、auto 或 bypass。"
	}
	release, err := sess.Acquire()
	if err != nil {
		return "当前会话不可更新审批模式。"
	}
	defer release()

	if err := sess.SetApprovalMode(ctx, &mode, func(saveCtx context.Context) error {
		return s.rt.Database.SetApprovalMode(saveCtx, sess.ID(), &mode, time.Now().UTC())
	}); err != nil {
		return "更新审批模式失败。"
	}
	return fmt.Sprintf("已将高危工具审批模式切换为：%s。", mode)
}

func (s *Service) cmdCompact(ctx context.Context, focus string) string {
	s.mu.Lock()
	sess := s.activeSess
	model := s.currentModel
	busy := s.workerRunning || s.activeTrack != nil
	s.mu.Unlock()

	if sess == nil {
		return "当前没有活跃会话。"
	}
	if busy {
		return "当前有任务正在执行，请待空闲后再执行 /compact。"
	}
	if model.ProviderID == "" || model.ModelID == "" {
		return "尚未配置可用模型，无法压缩上下文。"
	}
	release, err := sess.Acquire()
	if err != nil {
		return "当前会话不可压缩。"
	}
	op, err := s.rt.Coordinator.StartCompaction(ctx, sess, run.CompactSessionRequest{
		Model: model,
		Focus: focus,
	})
	release()
	if err != nil {
		return formatUserError(err)
	}
	res, err := op.Wait(ctx)
	if err != nil {
		return formatUserError(err)
	}
	if !res.Changed {
		return fmt.Sprintf("当前对话较短（约 %d tokens），无需压缩。", res.BeforeTokens)
	}
	return fmt.Sprintf("上下文压缩完成：约 %d -> %d tokens。", res.BeforeTokens, res.AfterTokens)
}

func (s *Service) cmdSchedules(ctx context.Context) string {
	items, err := s.rt.Proactive.List(ctx)
	if err != nil {
		return "读取定时任务列表失败。"
	}
	if len(items) == 0 {
		return "当前没有任何定时任务。你可以直接告诉我，比如「明天早上 9 点提醒我开会」。"
	}
	loc := s.rt.Config.Settings.Proactive.Location
	if loc == nil {
		loc = time.Local
	}
	var sb strings.Builder
	sb.WriteString("当前定时任务：\n")
	for _, item := range items {
		status := "启用"
		if !item.Enabled {
			status = "已结束"
		}
		when := "-"
		if !item.NextRunAt.IsZero() && item.Enabled {
			when = item.NextRunAt.In(loc).Format("2006-01-02 15:04")
		}
		if item.Kind == "cron" {
			fmt.Fprintf(&sb, "- %s [%s | cron %s | 下次 %s]\n", item.Name, status, item.CronExpr, when)
		} else {
			fmt.Fprintf(&sb, "- %s [%s | 一次性 | 时间 %s]\n", item.Name, status, when)
		}
	}
	return strings.TrimSpace(sb.String())
}

func (s *Service) cmdStatus(ctx context.Context) string {
	s.mu.Lock()
	sess := s.activeSess
	model := s.currentModel
	queued := len(s.queue)
	busy := s.activeTrack != nil
	s.mu.Unlock()

	modelStr := "未配置"
	if model.ProviderID != "" && model.ModelID != "" {
		modelStr = formatModelSpec(model)
	}
	workDir := "-"
	approvalMode := string(s.rt.Config.Settings.ApprovalMode)
	var runs uint64
	if sess != nil {
		workDir = sess.WorkDir()
		approvalMode = string(sess.ApprovalMode())
		runs = sess.Primary().Totals().Runs
	}
	activeSchedules := 0
	if items, err := s.rt.Proactive.List(ctx); err == nil {
		for _, item := range items {
			if item.Enabled {
				activeSchedules++
			}
		}
	}
	stateText := "空闲"
	if busy {
		stateText = "执行中"
	}
	hb := s.rt.Config.Settings.Proactive.Heartbeat
	hbText := "关闭"
	if hb.Enabled {
		hbText = fmt.Sprintf("开启（免打扰 %s，日上限 %d）", hb.QuietHours, hb.MaxPerDay)
	}
	return fmt.Sprintf(
		"Praxis 运行状态\n- 渠道: %s | 状态: %s（队列 %d）\n- 在线时长: %s\n- 当前模型: %s\n- 工作目录: %s\n- 审批模式: %s\n- 本段累计轮次: %d\n- 启用定时任务: %d\n- 主动关怀: %s",
		s.ch.Name(),
		stateText,
		queued,
		time.Since(s.startedAt).Round(time.Second),
		modelStr,
		workDir,
		approvalMode,
		runs,
		activeSchedules,
		hbText,
	)
}

func parseModelSpec(raw string) (core.ModelChoice, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 || len(fields) > 2 {
		return core.ModelChoice{}, false
	}
	providerID, modelID, ok := strings.Cut(fields[0], "/")
	if !ok || strings.TrimSpace(providerID) == "" || strings.TrimSpace(modelID) == "" {
		return core.ModelChoice{}, false
	}
	choice := core.ModelChoice{
		ProviderID: strings.TrimSpace(providerID),
		ModelID:    strings.TrimSpace(modelID),
	}
	if len(fields) == 2 {
		choice.ReasoningLevel = strings.TrimSpace(fields[1])
	}
	return choice, true
}

func formatModelSpec(c core.ModelChoice) string {
	if c.ReasoningLevel != "" {
		return fmt.Sprintf("%s/%s %s", c.ProviderID, c.ModelID, c.ReasoningLevel)
	}
	return fmt.Sprintf("%s/%s", c.ProviderID, c.ModelID)
}
