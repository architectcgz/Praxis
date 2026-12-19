package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/approval"
	"praxis/internal/channel"
	"praxis/internal/mcp"
	"praxis/internal/memory"
	"praxis/internal/platform"
	"praxis/internal/skill"
)

// handleControl 路由并执行全部 16 项显式斜杠控制与高危审批裁决指令。
func (s *Service) handleControl(
	ctx context.Context,
	roomID string,
	isGroup bool,
	msg channel.InboundMessage,
	raw string,
) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return
	}
	verb := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(raw, fields[0]))

	var reply string
	switch verb {
	case "/y", "/approve":
		reply = s.controlApproval(roomID, true, fields[1:])
	case "/n", "/deny":
		reply = s.controlApproval(roomID, false, fields[1:])
	case "/help":
		reply = controlsHelpText()
	case "/stop":
		reply = s.controlStop(roomID)
	case "/new":
		reply = s.controlNewSegment(ctx, roomID)
	case "/cd":
		reply = s.controlChangeDir(ctx, roomID, arg)
	case "/model":
		reply = s.controlModel(ctx, roomID, fields[1:])
	case "/mode":
		reply = s.controlApprovalMode(ctx, roomID, arg)
	case "/compact":
		reply = s.controlCompact(ctx, roomID, arg)
	case "/schedules":
		reply = s.controlSchedules(ctx, fields[1:])
	case "/bindroom":
		reply = s.controlBindRoom(ctx, isGroup, fields[1:])
	case "/mcp":
		reply = s.controlMCP(fields[1:])
	case "/skills":
		reply = s.controlSkills(ctx, roomID)
	case "/memory":
		reply = s.controlMemory(ctx, roomID)
	case "/reload":
		reply = s.controlReload(ctx)
	case "/status":
		reply = s.controlStatus(ctx, roomID, isGroup)
	default:
		reply = fmt.Sprintf("未知控制指令 %s，发送 /help 查看可用指令。", verb)
	}

	if strings.TrimSpace(reply) == "" {
		return
	}
	sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
	defer cancel()
	_ = s.sendReply(sendCtx, msg.ReplyTo(), reply)
}

func controlsHelpText() string {
	return strings.TrimSpace(`可用快捷控制指令：
/y [审批码]（或 /approve） - 放行当前挂起的高危工具调用
/n [审批码] [原因]（或 /deny） - 拒绝当前挂起的高危工具调用
/stop - 立即中止当前房间任务并清空待发队列
/new - 开启新的对话分段（长期记忆完整保留）
/cd [路径] - 查看或切换当前房间工作目录
/model [provider/model | default] - 查看或切换当前房间模型
/mode [ask|auto|bypass|default] - 查看或切换高危工具审批策略
/compact [关注点] - 手动触发上下文压缩与记忆提炼
/schedules [delete|pause|resume <名称或ID>] - 查看或管理定时任务
/bindroom [别名] - 生成 10 分钟群聊房间绑定码或查看已绑定群房间
/mcp [reconnect <名称>] - 查看 MCP 服务健康状态或手动重连
/skills - 查看当前房间智能体绑定的可用技能目录
/memory - 查看当前作用域可见的长期记忆文件清单
/reload - 原子热重载 config.yaml、人设、技能与 MCP 配置
/status - 查看当前房间状态、模型、审批、定时与锚点槽位
/help - 显示本帮助`)
}

// controlApproval 仅受理显式 /y、/n、/approve、/deny 审批裁决，绝不匹配日常口语回复。
func (s *Service) controlApproval(roomID string, approved bool, args []string) string {
	var (
		shortID string
		reason  string
	)
	if len(args) > 0 {
		first := strings.TrimSpace(args[0])
		if approved {
			shortID = first
		} else if isShortIDToken(first) {
			shortID = first
			if len(args) > 1 {
				reason = strings.TrimSpace(strings.Join(args[1:], " "))
			}
		} else {
			reason = strings.TrimSpace(strings.Join(args, " "))
		}
	}

	err := s.deps.Engine.ResolveApproval(approval.Decision{
		RoomID:   roomID,
		ShortID:  shortID,
		Approved: approved,
		Reason:   reason,
	})
	if err != nil {
		return core.UserMessageOf(err)
	}
	if approved {
		if shortID != "" {
			return fmt.Sprintf("已放行审批 [%s]，继续执行。", shortID)
		}
		return "已放行当前高危工具调用，继续执行。"
	}
	if shortID != "" {
		return fmt.Sprintf("已拒绝审批 [%s]。", shortID)
	}
	return "已拒绝当前高危工具调用。"
}

func isShortIDToken(token string) bool {
	if len(token) < 3 || len(token) > 8 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func (s *Service) controlStop(roomID string) string {
	cleared := s.discardRoomBuffers(roomID)
	cancelled := s.deps.Engine.CancelRoom(roomID)
	if cancelled {
		return "已发送停止信号并清空待发队列。"
	}
	if cleared {
		return "已清空尚未派发的防抖消息。"
	}
	return "当前房间没有正在运行的任务。"
}

func (s *Service) controlNewSegment(ctx context.Context, roomID string) string {
	s.discardRoomBuffers(roomID)
	if st := s.deps.Engine.RoomStatus(roomID); st.Kind != core.RoomIdle {
		return "当前房间有任务正在执行，请等待完成或先发送 /stop 再开启新对话段。"
	}
	nextSeg, err := s.deps.Engine.ResetRoomSegment(ctx, roomID)
	if err != nil {
		return core.UserMessageOf(err)
	}
	return fmt.Sprintf("已开启新对话分段 #%d（工作目录与长期记忆完整保留）。", nextSeg)
}

func (s *Service) controlChangeDir(ctx context.Context, roomID, arg string) string {
	if arg == "" {
		meta, err := s.roomMeta(ctx, roomID)
		if err != nil {
			return core.UserMessageOf(err)
		}
		return fmt.Sprintf("当前房间工作目录：%s", meta.WorkDir)
	}
	s.discardRoomBuffers(roomID)
	if err := s.deps.Engine.ChangeRoomWorkDir(ctx, roomID, arg); err != nil {
		return core.UserMessageOf(err)
	}
	meta, err := s.roomMeta(ctx, roomID)
	if err != nil {
		return "已切换当前房间工作目录。"
	}
	return fmt.Sprintf("当前房间工作目录已切换为：%s", meta.WorkDir)
}

func (s *Service) controlModel(ctx context.Context, roomID string, args []string) string {
	snap := s.snapshot()
	if snap == nil || snap.Catalog == nil || len(snap.Catalog.List()) == 0 {
		return "尚未配置任何可用模型，请先编辑 config.yaml 并发送 /reload。"
	}

	if len(args) == 0 {
		meta, _ := s.roomMeta(ctx, roomID)
		activeRef := meta.ActiveModel
		if activeRef == "" {
			activeRef = snap.Catalog.DefaultChoice().Ref()
		}
		var b strings.Builder
		b.WriteString("可用模型列表（发送 /model provider/model 切换，或 /model default 恢复默认）：\n")
		for _, spec := range snap.Catalog.List() {
			ref := spec.Ref()
			mark := "  "
			if ref == activeRef {
				mark = "* "
			}
			line := fmt.Sprintf("%s%s", mark, ref)
			if len(spec.ReasoningLevels) > 0 {
				line += fmt.Sprintf(" (推理档位: %s)", strings.Join(spec.ReasoningLevels, "/"))
			}
			b.WriteString(line + "\n")
		}
		return strings.TrimSpace(b.String())
	}

	if strings.EqualFold(args[0], "default") || strings.EqualFold(args[0], "reset") {
		if err := s.deps.Engine.ChangeRoomModel(ctx, roomID, ""); err != nil {
			return core.UserMessageOf(err)
		}
		return fmt.Sprintf("已恢复使用默认模型（%s）。", snap.Catalog.DefaultChoice().Ref())
	}

	ref := strings.TrimSpace(args[0])
	if len(args) >= 2 {
		if _, err := snap.Catalog.ResolveRef(ref, args[1]); err != nil {
			return core.UserMessageOf(err)
		}
	}
	if err := s.deps.Engine.ChangeRoomModel(ctx, roomID, ref); err != nil {
		return core.UserMessageOf(err)
	}
	if len(args) >= 2 {
		return fmt.Sprintf("已切换当前房间模型为 %s（推理档位按模型默认或 AGENT.md 配置生效）。", ref)
	}
	return fmt.Sprintf("已切换当前房间模型为 %s。", ref)
}

func (s *Service) controlApprovalMode(ctx context.Context, roomID, arg string) string {
	if arg == "" {
		meta, err := s.roomMeta(ctx, roomID)
		if err != nil {
			return core.UserMessageOf(err)
		}
		effective := s.effectiveApprovalMode(meta)
		source := "全局默认"
		if meta.ApprovalMode != nil {
			source = "房间覆盖"
		}
		return fmt.Sprintf("当前高危工具审批模式：%s（%s；可选 ask / auto / bypass / default）。", effective, source)
	}

	lower := strings.ToLower(strings.TrimSpace(arg))
	if lower == "default" || lower == "reset" {
		if err := s.deps.Engine.ChangeRoomApprovalMode(ctx, roomID, nil); err != nil {
			return core.UserMessageOf(err)
		}
		return "已恢复继承全局审批策略。"
	}

	mode := core.ApprovalMode(lower)
	if !mode.Valid() {
		return "审批模式仅支持 ask、auto、bypass 或 default。"
	}
	if err := s.deps.Engine.ChangeRoomApprovalMode(ctx, roomID, &mode); err != nil {
		return core.UserMessageOf(err)
	}
	return fmt.Sprintf("已将当前房间审批模式切换为：%s。", mode)
}

func (s *Service) controlCompact(ctx context.Context, roomID, focus string) string {
	if st := s.deps.Engine.RoomStatus(roomID); st.Kind != core.RoomIdle {
		return "当前房间有任务正在执行，请等待空闲后再执行 /compact。"
	}
	out, err := s.deps.Engine.CompactRoom(ctx, roomID, focus)
	if err != nil {
		return core.UserMessageOf(err)
	}
	if !out.Changed {
		return fmt.Sprintf("当前对话较短（约 %d tokens），无需压缩。", out.BeforeTokens)
	}
	if out.FlushedMemory {
		return fmt.Sprintf("上下文压缩完成（已先提炼持久记忆）：约 %d -> %d tokens。", out.BeforeTokens, out.AfterTokens)
	}
	return fmt.Sprintf("上下文压缩完成：约 %d -> %d tokens。", out.BeforeTokens, out.AfterTokens)
}

func (s *Service) controlSchedules(ctx context.Context, args []string) string {
	if s.deps.Proactive == nil {
		return "定时调度器未初始化。"
	}
	if len(args) >= 2 {
		action := strings.ToLower(args[0])
		target := strings.TrimSpace(strings.Join(args[1:], " "))
		switch action {
		case "delete", "del", "rm":
			deleted, err := s.deps.Proactive.Delete(ctx, target)
			if err != nil {
				return core.UserMessageOf(err)
			}
			return fmt.Sprintf("已删除定时任务「%s」（%s）。", deleted.Name, deleted.ID)
		case "pause", "disable":
			updated, err := s.deps.Proactive.Toggle(ctx, target, false)
			if err != nil {
				return core.UserMessageOf(err)
			}
			return fmt.Sprintf("已暂停定时任务「%s」。", updated.Name)
		case "resume", "enable":
			updated, err := s.deps.Proactive.Toggle(ctx, target, true)
			if err != nil {
				return core.UserMessageOf(err)
			}
			return fmt.Sprintf("已恢复定时任务「%s」。", updated.Name)
		}
	}

	items, err := s.deps.Proactive.List(ctx)
	if err != nil {
		return core.UserMessageOf(err)
	}
	if len(items) == 0 {
		return "当前没有任何定时任务。你可以直接告诉我需要设置什么提醒或周期检查。"
	}

	loc := s.proactiveLocation()
	var b strings.Builder
	b.WriteString("当前定时任务：\n")
	for _, item := range items {
		state := "启用"
		if !item.Enabled {
			state = "停用"
		}
		when := "-"
		if item.Enabled && !item.NextRunAt.IsZero() {
			when = item.NextRunAt.In(loc).Format("2006-01-02 15:04")
		}
		if item.Kind == core.ScheduleCron {
			fmt.Fprintf(
				&b,
				"- %s [%s | cron %s | 下次 %s | 策略 %s]\n",
				item.Name,
				state,
				item.CronExpr,
				when,
				item.ApprovalPolicy,
			)
		} else {
			fmt.Fprintf(
				&b,
				"- %s [%s | 一次性 | 时间 %s | 策略 %s]\n",
				item.Name,
				state,
				when,
				item.ApprovalPolicy,
			)
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) controlBindRoom(ctx context.Context, isGroup bool, args []string) string {
	if isGroup {
		return "请在私聊或终端发送 /bindroom <别名> 生成 10 分钟绑定码，再到目标群内 @各机器人 发送 /bindroom <别名> <绑定码>。"
	}
	if len(args) == 0 {
		return s.listGroupRooms(ctx)
	}

	alias := strings.TrimSpace(args[0])
	if !platform.ValidResourceName(alias) {
		return "群聊房间别名仅支持字母、数字、连字符和下划线（不超过 64 字符）。"
	}

	room, err := s.deps.DB.GetRoomByAlias(ctx, alias)
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			return core.UserMessageOf(err)
		}
		workDir := ""
		if snap := s.snapshot(); snap != nil {
			workDir = snap.WorkDir
		}
		room, err = s.deps.Engine.CreateGroupRoom(ctx, alias, nil, workDir)
		if err != nil {
			return core.UserMessageOf(err)
		}
	} else if room.Kind != core.RoomGroup {
		return fmt.Sprintf("别名 %q 已被非群聊房间占用，请换一个别名。", alias)
	}

	ticket, err := s.issueRoomBindTicket(room)
	if err != nil {
		return "生成群聊绑定码失败，请稍后重试。"
	}
	return fmt.Sprintf(
		"已为群聊房间「%s」（%s）生成 10 分钟内可多次使用的绑定码：%s\n"+
			"请在目标 QQ 群中同时 @需要加入该房间的机器人，并发送：\n/bindroom %s %s",
		room.Alias,
		room.ID,
		ticket.code,
		room.Alias,
		ticket.code,
	)
}

func (s *Service) listGroupRooms(ctx context.Context) string {
	rooms, err := s.deps.DB.ListRooms(ctx)
	if err != nil {
		return core.UserMessageOf(err)
	}
	var b strings.Builder
	count := 0
	for _, room := range rooms {
		if room.Kind != core.RoomGroup {
			continue
		}
		count++
		bindings, _ := s.deps.DB.ListRoomBindings(ctx, room.ID)
		var botIDs []string
		for _, item := range bindings {
			botIDs = append(botIDs, item.BotID)
		}
		botText := "未绑定机器人"
		if len(botIDs) > 0 {
			botText = "已绑定机器人: " + strings.Join(botIDs, ", ")
		}
		fmt.Fprintf(&b, "- %s (%s) | 成员: %s | %s\n", room.Alias, room.ID, strings.Join(room.Members, ", "), botText)
	}
	if count == 0 {
		return "当前没有群聊房间。发送 /bindroom <别名> 可创建并生成 10 分钟群绑定码。"
	}
	return "已创建的群聊房间：\n" + strings.TrimSpace(b.String())
}

func (s *Service) controlMCP(args []string) string {
	if s.deps.MCP == nil {
		return "MCP 管理器未初始化。"
	}
	if len(args) >= 2 && strings.EqualFold(args[0], "reconnect") {
		name := strings.TrimSpace(args[1])
		if err := s.deps.MCP.Reconnect(name); err != nil {
			return core.UserMessageOf(err)
		}
		return fmt.Sprintf("已触发 MCP 服务 %q 立即重连。", name)
	}

	statuses := s.deps.MCP.Status()
	if len(statuses) == 0 {
		return "当前未配置任何 MCP 服务。"
	}

	var b strings.Builder
	b.WriteString("MCP 服务状态：\n")
	for _, st := range statuses {
		line := fmt.Sprintf("- %s [%s | %s | 工具 %d]", st.Name, st.Transport, st.State, st.ToolCount)
		if st.State == mcp.StateDisconnected && st.LastError != "" {
			line += fmt.Sprintf(" 错误: %s", truncateControlText(st.LastError, 120))
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) controlSkills(ctx context.Context, roomID string) string {
	var store *skill.Store
	if s.deps.SkillStore != nil {
		store = s.deps.SkillStore()
	}
	snap := s.snapshot()
	if store == nil || snap == nil {
		return "技能目录尚未就绪。"
	}

	meta, err := s.roomMeta(ctx, roomID)
	if err != nil {
		return core.UserMessageOf(err)
	}
	connectedMCPs := s.deps.MCP.ConnectedServers()

	var b strings.Builder
	total := 0
	for _, memberID := range meta.Members {
		agent, ok := snap.Agents.Get(memberID)
		if !ok {
			continue
		}
		bound := store.CatalogForAgent(agent, meta.WorkDir, connectedMCPs)
		total += len(bound)
		fmt.Fprintf(&b, "[%s (@%s)] (%d 项)\n", agent.Name, agent.ID, len(bound))
		if len(bound) == 0 {
			b.WriteString("  (无绑定技能)\n")
			continue
		}
		for _, item := range bound {
			fmt.Fprintf(&b, "  - %s [%s]: %s\n", item.Name, item.Scope, item.Description)
		}
	}
	if total == 0 && b.Len() == 0 {
		return "当前房间没有可用的已绑定技能。"
	}
	return "当前房间可用技能：\n" + strings.TrimSpace(b.String())
}

func (s *Service) controlMemory(ctx context.Context, roomID string) string {
	if s.deps.Memory == nil {
		return "记忆存储未初始化。"
	}
	meta, err := s.roomMeta(ctx, roomID)
	if err != nil {
		return core.UserMessageOf(err)
	}
	agentID := core.AgentPrimaryID
	if len(meta.Members) > 0 {
		agentID = meta.Members[0]
	}

	var view *memory.ScopedView
	if meta.Kind == core.RoomGroup {
		view = s.deps.Memory.ForGroupRoom(meta.ID, agentID)
	} else {
		view = s.deps.Memory.ForC2C(agentID)
	}

	entries, err := view.List()
	if err != nil {
		return core.UserMessageOf(err)
	}
	if len(entries) == 0 {
		return "当前作用域下暂无持久化记忆文件。"
	}

	loc := s.proactiveLocation()
	var b strings.Builder
	b.WriteString("当前作用域可见长期记忆：\n")
	for _, item := range entries {
		perm := "RO"
		if item.Writable {
			perm = "RW"
		}
		fmt.Fprintf(
			&b,
			"- %s [%s | %d B | 更新 %s]\n",
			item.Target,
			perm,
			item.SizeBytes,
			item.UpdatedAt.In(loc).Format("2006-01-02 15:04"),
		)
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) controlReload(ctx context.Context) string {
	if s.deps.Reload == nil {
		return "当前运行模式未启用热重载回调。"
	}
	report, err := s.deps.Reload(ctx)
	if err != nil {
		return "热重载失败（已保留旧配置不变）：" + core.UserMessageOf(err)
	}
	msg := fmt.Sprintf(
		"配置热重载完成：模型 %d 个，智能体 %d 个，已配置 MCP %d 个，发现全局技能 %d 个。",
		report.ModelsCount,
		report.AgentsCount,
		report.MCPCount,
		report.SkillsCount,
	)
	if report.Note != "" {
		msg += "\n" + report.Note
	}
	return msg
}

func (s *Service) controlStatus(ctx context.Context, roomID string, isGroup bool) string {
	snap := s.snapshot()
	meta, metaErr := s.roomMeta(ctx, roomID)
	st := s.deps.Engine.RoomStatus(roomID)

	stateText := "空闲"
	switch st.Kind {
	case core.RoomRunning:
		stateText = fmt.Sprintf("执行中 (%s, 第 %d 轮)", st.Speaker, st.Turn)
	case core.RoomWaitingApproval:
		if st.Pending != nil {
			stateText = fmt.Sprintf("等待审批 [%s] (%s)", st.Pending.ShortID, st.Pending.ToolName)
		} else {
			stateText = "等待审批"
		}
	case core.RoomCompacting:
		stateText = "上下文压缩中"
	}

	modelText := "未配置"
	if metaErr == nil && meta.ActiveModel != "" {
		modelText = meta.ActiveModel + " (房间覆盖)"
	} else if snap != nil && snap.Catalog != nil {
		if ref := snap.Catalog.DefaultChoice().Ref(); ref != "" {
			modelText = ref
		}
	}

	workDir := "-"
	approvalMode := "-"
	segment := 1
	membersText := "-"
	roomLabel := roomID
	if metaErr == nil {
		workDir = meta.WorkDir
		approvalMode = string(s.effectiveApprovalMode(meta))
		segment = meta.ActiveSegment
		if len(meta.Members) > 0 {
			membersText = strings.Join(meta.Members, ", ")
		}
		if meta.Alias != "" {
			roomLabel = fmt.Sprintf("%s (%s)", meta.Alias, meta.ID)
		}
	}

	activeSchedules := 0
	if s.deps.Proactive != nil {
		if items, err := s.deps.Proactive.List(ctx); err == nil {
			for _, item := range items {
				if item.Enabled {
					activeSchedules++
				}
			}
		}
	}

	connectedMCP := 0
	totalMCP := 0
	if s.deps.MCP != nil {
		statuses := s.deps.MCP.Status()
		totalMCP = len(statuses)
		for _, item := range statuses {
			if item.State == mcp.StateConnected {
				connectedMCP++
			}
		}
	}

	hbText := "关闭"
	if snap != nil && snap.Proactive.Heartbeat.Enabled {
		hb := snap.Proactive.Heartbeat
		hbText = fmt.Sprintf(
			"开启（空闲 %dm / 冷却 %dm / 免打扰 %s / 日上限 %d）",
			hb.MinIdleMinutes,
			hb.CooldownMinutes,
			hb.QuietHours,
			hb.MaxPerDay,
		)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Praxis 运行状态\n")
	fmt.Fprintf(&b, "- 渠道: %s | 在线时长: %s\n", s.deps.Channel.Name(), time.Since(s.startedAt).Round(time.Second))
	fmt.Fprintf(&b, "- 当前房间: %s | 分段: #%d | 状态: %s\n", roomLabel, segment, stateText)
	fmt.Fprintf(&b, "- 智能体成员: %s\n", membersText)
	fmt.Fprintf(&b, "- 当前模型: %s\n", modelText)
	fmt.Fprintf(&b, "- 工作目录: %s\n", workDir)
	fmt.Fprintf(&b, "- 审批模式: %s\n", approvalMode)
	fmt.Fprintf(&b, "- MCP 服务: %d/%d 已连接 | 启用定时任务: %d\n", connectedMCP, totalMCP, activeSchedules)
	fmt.Fprintf(&b, "- 主动关怀: %s", hbText)
	if isGroup && s.deps.QQPool != nil {
		slots := s.deps.QQPool.Anchors().RemainingSlots(roomID)
		fmt.Fprintf(&b, "\n- 群聊可用被动锚点槽位: %d", slots)
	}
	return b.String()
}

func (s *Service) roomMeta(ctx context.Context, roomID string) (core.RoomMeta, error) {
	if room, ok := s.deps.Engine.Room(roomID); ok {
		return room.Meta(), nil
	}
	return s.deps.DB.GetRoom(ctx, roomID)
}

func (s *Service) effectiveApprovalMode(meta core.RoomMeta) core.ApprovalMode {
	if meta.ApprovalMode != nil && meta.ApprovalMode.Valid() {
		return *meta.ApprovalMode
	}
	if snap := s.snapshot(); snap != nil && snap.Approval.Mode.Valid() {
		return snap.Approval.Mode
	}
	return core.ApprovalAsk
}

func (s *Service) proactiveLocation() *time.Location {
	if snap := s.snapshot(); snap != nil && snap.Proactive.Location != nil {
		return snap.Proactive.Location
	}
	return time.Local
}

func truncateControlText(s string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "..."
}
