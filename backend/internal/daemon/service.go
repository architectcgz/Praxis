// Package daemon 提供薄入站路由、主人认证、多机器人群聊去重、斜杠控制、事件投影与主动调度衔接。
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/channel/console"
	"praxis/internal/channel/qq"
	"praxis/internal/config"
	"praxis/internal/engine"
	"praxis/internal/mcp"
	"praxis/internal/memory"
	"praxis/internal/proactive"
	"praxis/internal/skill"
	"praxis/internal/storage/sqlite"
)

const (
	stateKeyOwnerOpenID = "owner_openid"

	roomBindCodeTTL = 10 * time.Minute
	controlDedupTTL = 2 * time.Second
	outboundTimeout = 30 * time.Second
	consoleStreamMS = 60 * time.Millisecond
	defaultStreamMS = 400 * time.Millisecond
	defaultDedupMS  = 400 * time.Millisecond
	defaultDebounce = 1200 * time.Millisecond
)

// ReloadReport 汇总一次 /reload 原子热重载后的模型、智能体、技能与 MCP 状态。
type ReloadReport struct {
	ModelsCount int
	AgentsCount int
	MCPCount    int
	SkillsCount int
	Note        string
}

// ReloadFunc 由顶层装配根注入，负责执行配置、技能与 MCP 的原子热重载。
type ReloadFunc func(ctx context.Context) (ReloadReport, error)

// Dependencies 定义守护路由层构造期注入的全部只读协作依赖。
type Dependencies struct {
	Config     *config.Holder
	DB         *sqlite.Database
	Memory     *memory.Store
	SkillStore func() *skill.Store
	MCP        *mcp.Manager
	Engine     *engine.Engine
	Proactive  *proactive.Scheduler
	Channel    channel.Channel
	QQPool     *qq.BotPool
	Reload     ReloadFunc
}

type roomBindTicket struct {
	roomID    string
	alias     string
	code      string
	expiresAt time.Time
}

type groupDedupKey struct {
	roomID string
	text   string
}

type groupDedupBatch struct {
	roomID      string
	text        string
	agents      []string
	replyTarget channel.OutboundTarget
	timer       *time.Timer
}

// Service 是消息渠道与核心运行时引擎之间的薄协调服务。
// mu 仅保护认证状态、短期绑定码表及防抖/去重定时器索引，持锁期间严禁执行 I/O、网络或引擎调用。
type Service struct {
	deps      Dependencies
	startedAt time.Time

	runCtx    context.Context
	runCancel context.CancelFunc
	bgWG      sync.WaitGroup

	mu               sync.Mutex
	closing          bool
	ownerID          string
	pairingCode      string
	roomBindCodes    map[string]roomBindTicket
	c2cDebounceBuf   []channel.InboundMessage
	c2cDebounceTimer *time.Timer
	c2cDebounceGen   uint64
	groupDedup       map[groupDedupKey]*groupDedupBatch
	recentControls   map[string]time.Time
}

// NewService 构造常驻守护路由服务；构造后需调用 Init 完成主房间预热、绑定回填与主人初始化。
func NewService(deps Dependencies) *Service {
	runCtx, cancel := context.WithCancel(context.Background())
	return &Service{
		deps:           deps,
		startedAt:      time.Now(),
		runCtx:         runCtx,
		runCancel:      cancel,
		roomBindCodes:  make(map[string]roomBindTicket),
		groupDedup:     make(map[groupDedupKey]*groupDedupBatch),
		recentControls: make(map[string]time.Time),
	}
}

// Init 预热主伴侣房间、回填已持久化的 QQ 群房间绑定并初始化唯一主人身份或首次配对码。
func (s *Service) Init(ctx context.Context) error {
	if _, err := s.deps.Engine.EnsureC2CRoom(ctx); err != nil {
		return err
	}
	if err := s.hydrateRoomBindings(ctx); err != nil {
		return err
	}
	return s.initOwner(ctx)
}

// PrintStartupBanner 向标准错误打印启动摘要及未绑定主人时的一次性 6 位配对码。
func (s *Service) PrintStartupBanner() {
	snap := s.snapshot()
	chName := s.deps.Channel.Name()

	defaultModel := "(unconfigured)"
	if snap != nil && snap.Catalog != nil {
		if choice := snap.Catalog.DefaultChoice(); choice.Ref() != "" {
			defaultModel = choice.Ref()
		}
	}
	agentCount := 0
	if snap != nil {
		agentCount = snap.Agents.Len()
	}

	s.mu.Lock()
	owner := s.ownerID
	code := s.pairingCode
	s.mu.Unlock()

	if chName == "qq" && s.deps.QQPool != nil {
		fmt.Fprintf(
			os.Stderr,
			"[INFO] Praxis started (channel=qq, bots=%d, agents=%d, model=%s)\n",
			s.deps.QQPool.EnabledCount(),
			agentCount,
			defaultModel,
		)
		if owner == "" && code != "" {
			fmt.Fprintf(
				os.Stderr,
				"[INFO] QQ owner not bound yet. Send \"/bind %s\" to the bot in private chat.\n",
				code,
			)
		}
		return
	}

	fmt.Fprintf(
		os.Stderr,
		"[INFO] Praxis local console ready (agents=%d, model=%s). Type /help for controls.\n",
		agentCount,
		defaultModel,
	)
}

// Shutdown 停止所有挂起防抖与去重定时器、取消后台投递并在 ctx 截止前排空在途协程。
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	if s.c2cDebounceTimer != nil {
		s.c2cDebounceTimer.Stop()
		s.c2cDebounceTimer = nil
	}
	s.c2cDebounceBuf = nil
	s.c2cDebounceGen++
	for key, batch := range s.groupDedup {
		if batch.timer != nil {
			batch.timer.Stop()
		}
		delete(s.groupDedup, key)
	}
	clear(s.roomBindCodes)
	clear(s.recentControls)
	s.mu.Unlock()

	s.runCancel()

	done := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DispatchScheduledJob 供 proactive.Scheduler 回调，在隔离通道运行定时任务并主动投递结果。
func (s *Service) DispatchScheduledJob(ctx context.Context, job core.Schedule) error {
	targetRoom := strings.TrimSpace(job.TargetRoomID)
	if targetRoom == "" {
		targetRoom = core.DefaultC2CRoomID
	}

	if targetRoom == core.DefaultC2CRoomID && s.deps.Channel.Name() == "qq" && s.currentOwnerID() == "" {
		slog.Info("skipping scheduled job because qq owner is not bound yet", "schedule", job.Name)
		return nil
	}

	slog.Info(
		"scheduled job triggered",
		"scheduleId", job.ID,
		"name", job.Name,
		"targetRoom", targetRoom,
	)

	err := s.deps.Engine.RunJob(ctx, job, func(deliverCtx context.Context, delivery engine.JobDelivery) error {
		text := strings.TrimSpace(delivery.Text)
		if text == "" && delivery.Err != nil {
			text = fmt.Sprintf("定时任务「%s」执行失败：%s", job.Name, core.UserMessageOf(delivery.Err))
		}
		if text == "" {
			return nil
		}
		if targetRoom == core.DefaultC2CRoomID {
			return s.sendProactiveC2C(deliverCtx, text)
		}
		return s.sendGroupAsAgent(
			deliverCtx,
			targetRoom,
			delivery.AgentID,
			delivery.Speaker,
			text,
		)
	})
	return err
}

// DispatchHeartbeat 供 proactive.Scheduler 回调，在 c2c-main 单协程邮箱内执行主动关怀判定与推送。
func (s *Service) DispatchHeartbeat(ctx context.Context, info proactive.HeartbeatInfo) (bool, error) {
	if s.deps.Channel.Name() == "qq" && s.currentOwnerID() == "" {
		return false, nil
	}
	out, err := s.deps.Engine.SubmitHeartbeat(ctx, engine.HeartbeatTick{
		Now:            info.Now,
		LastUserChatAt: info.LastUserChatAt,
		MinIdle:        info.MinIdle,
		Upcoming:       info.Upcoming,
		Deliver: func(deliverCtx context.Context, text string) error {
			return s.sendProactiveC2C(deliverCtx, text)
		},
	})
	if err != nil {
		return false, err
	}
	return out.Sent, nil
}

func (s *Service) hydrateRoomBindings(ctx context.Context) error {
	if s.deps.QQPool == nil {
		return nil
	}
	rooms, err := s.deps.DB.ListRooms(ctx)
	if err != nil {
		return err
	}
	for _, room := range rooms {
		if room.Kind != core.RoomGroup {
			continue
		}
		bindings, listErr := s.deps.DB.ListRoomBindings(ctx, room.ID)
		if listErr != nil {
			slog.Warn("list room bindings during startup failed", "roomId", room.ID, "error", listErr)
			continue
		}
		for _, b := range bindings {
			if b.ChannelType == "qq" {
				s.deps.QQPool.BindRoom(b.RoomID, b.BotID, b.ExternalChatID)
			}
		}
	}
	return nil
}

// dispatchUserTurn 在后台协程提交用户轮次，按回复目标是否为群聊分流到群聊或私聊投影。
func (s *Service) dispatchUserTurn(
	roomID string,
	text string,
	mentioned []string,
	replyTarget channel.OutboundTarget,
) {
	s.launchBG(func(ctx context.Context) {
		if replyTarget.IsGroup {
			s.runGroupTurn(ctx, roomID, text, mentioned, replyTarget)
			return
		}
		s.runC2CTurn(ctx, text, replyTarget)
	})
}

// runC2CTurn 在主伴侣私聊房间执行一轮用户对话并流式或分片回复。
func (s *Service) runC2CTurn(
	ctx context.Context,
	text string,
	target channel.OutboundTarget,
) {
	roomID := core.DefaultC2CRoomID
	var stream *channel.ThrottledStream
	if s.c2cStreamEnabled(target.BotID) {
		interval, maxRunes := s.streamParams(target.BotID)
		stream = channel.NewThrottledStream(ctx, s.deps.Channel, target, interval, maxRunes)
	}

	display := &c2cDisplay{
		svc:    s,
		target: target,
		stream: stream,
	}

	outcome, err := s.deps.Engine.SubmitUserTurn(ctx, roomID, engine.UserTurn{
		Text:    text,
		OnEvent: display.handleEvent,
	})

	reply := display.fullText()
	if reply == "" && len(outcome.Replies) > 0 {
		reply = strings.TrimSpace(outcome.Replies[len(outcome.Replies)-1].Text)
	}

	var notice string
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, core.ErrCancelled) {
			notice = "已停止当前任务。"
		} else {
			notice = core.UserMessageOf(err)
		}
	} else if len(outcome.Replies) > 0 {
		last := outcome.Replies[len(outcome.Replies)-1]
		if last.Outcome == core.OutcomeInterrupted {
			notice = "已停止当前任务。"
		}
	}

	if notice != "" {
		if reply != "" {
			reply = reply + "\n\n" + notice
		} else {
			reply = notice
		}
	}
	if reply == "" {
		reply = "（本轮未生成文本回复）"
	}

	sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
	defer cancel()
	if stream != nil {
		if finishErr := stream.Finish(sendCtx, reply); finishErr != nil {
			slog.Warn("finish c2c stream failed", "roomId", roomID, "error", finishErr)
		}
		return
	}
	if sendErr := s.sendReply(sendCtx, target, reply); sendErr != nil {
		slog.Warn("send c2c reply failed", "roomId", roomID, "error", sendErr)
	}
}

func (s *Service) runGroupTurn(
	ctx context.Context,
	roomID string,
	text string,
	mentioned []string,
	fallbackTarget channel.OutboundTarget,
) {
	display := &groupDisplay{
		svc:    s,
		roomID: roomID,
		runs:   make(map[string]*turnAccumulator),
	}

	_, err := s.deps.Engine.SubmitUserTurn(ctx, roomID, engine.UserTurn{
		Text:            text,
		MentionedAgents: mentioned,
		OnEvent:         display.handleEvent,
	})
	if err != nil && !display.hasSent() {
		notice := core.UserMessageOf(err)
		if errors.Is(err, context.Canceled) || errors.Is(err, core.ErrCancelled) {
			notice = "已停止当前任务。"
		}
		sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
		defer cancel()
		if sendErr := s.sendReply(sendCtx, fallbackTarget, notice); sendErr != nil {
			slog.Warn("send group error notice failed", "roomId", roomID, "error", sendErr)
		}
	}
}

type turnAccumulator struct {
	buf         strings.Builder
	turnHasText bool
}

func (a *turnAccumulator) beginTurn() {
	a.turnHasText = false
}

func (a *turnAccumulator) appendDelta(delta string) string {
	if delta == "" {
		return a.buf.String()
	}
	// 后续轮次产生正文前追加双换行，完整保留前几轮输出而不覆盖 Turn 1。
	if !a.turnHasText && a.buf.Len() > 0 {
		a.buf.WriteString("\n\n")
	}
	a.turnHasText = true
	a.buf.WriteString(delta)
	return a.buf.String()
}

func (a *turnAccumulator) text() string {
	return strings.TrimSpace(a.buf.String())
}

// c2cDisplay 投影私聊多轮流式事件，跨工具轮次保留历史正文并通过 ThrottledStream 节流推送。
type c2cDisplay struct {
	svc    *Service
	target channel.OutboundTarget
	stream *channel.ThrottledStream

	mu  sync.Mutex
	acc turnAccumulator
}

func (d *c2cDisplay) fullText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acc.text()
}

func (d *c2cDisplay) handleEvent(ev core.StreamEvent) {
	switch ev.Kind {
	case core.EventTurnStarted:
		d.mu.Lock()
		d.acc.beginTurn()
		d.mu.Unlock()

	case core.EventTextDelta:
		d.mu.Lock()
		display := d.acc.appendDelta(ev.Text)
		d.mu.Unlock()
		if d.stream != nil {
			d.stream.Push(display)
		}

	case core.EventToolState:
		slog.Info(
			"tool state",
			"roomId", ev.RoomID,
			"runId", ev.RunID,
			"tool", ev.ToolName,
			"step", ev.ToolStep,
			"ok", ev.ToolOK,
		)
		if d.stream == nil || ev.ToolStep != "started" {
			return
		}
		d.mu.Lock()
		empty := d.acc.buf.Len() == 0
		d.mu.Unlock()
		if empty {
			d.stream.Push(fmt.Sprintf("正在执行 `%s`...", ev.ToolName))
		}

	case core.EventApprovalRequired:
		d.svc.deliverC2CApprovalPrompt(ev, d.target)
	}
}

// groupDisplay 投影群聊多智能体事件，按 RunID 聚合多轮文本并在每个智能体结束时有序发群。
type groupDisplay struct {
	svc    *Service
	roomID string

	mu      sync.Mutex
	runs    map[string]*turnAccumulator
	sentAny bool
}

func (d *groupDisplay) hasSent() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sentAny
}

func (d *groupDisplay) handleEvent(ev core.StreamEvent) {
	switch ev.Kind {
	case core.EventTurnStarted:
		d.mu.Lock()
		acc := d.ensureRunLocked(ev.RunID)
		acc.beginTurn()
		d.mu.Unlock()

	case core.EventTextDelta:
		d.mu.Lock()
		acc := d.ensureRunLocked(ev.RunID)
		acc.appendDelta(ev.Text)
		d.mu.Unlock()

	case core.EventToolState:
		slog.Info(
			"group tool state",
			"roomId", ev.RoomID,
			"runId", ev.RunID,
			"agentId", ev.AgentID,
			"tool", ev.ToolName,
			"step", ev.ToolStep,
			"ok", ev.ToolOK,
		)

	case core.EventApprovalRequired:
		d.svc.deliverGroupApprovalPrompt(ev)

	case core.EventRunFinished:
		d.mu.Lock()
		acc := d.runs[ev.RunID]
		delete(d.runs, ev.RunID)
		var text string
		if acc != nil {
			text = acc.text()
		}
		d.mu.Unlock()

		if text == "" {
			text = strings.TrimSpace(ev.Text)
		}
		switch {
		case ev.Outcome == core.OutcomeInterrupted:
			if text != "" {
				text += "\n\n已停止当前任务。"
			} else {
				text = "已停止当前任务。"
			}
		case ev.ErrText != "":
			if text != "" {
				text += "\n\n" + ev.ErrText
			} else {
				text = ev.ErrText
			}
		}
		if text == "" {
			return
		}

		d.mu.Lock()
		d.sentAny = true
		d.mu.Unlock()

		sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
		defer cancel()
		if err := d.svc.sendGroupAsAgent(
			sendCtx,
			d.roomID,
			ev.AgentID,
			ev.Speaker,
			text,
		); err != nil {
			slog.Warn(
				"send group agent reply failed",
				"roomId", d.roomID,
				"agentId", ev.AgentID,
				"error", err,
			)
		}
	}
}

func (d *groupDisplay) ensureRunLocked(runID string) *turnAccumulator {
	acc, ok := d.runs[runID]
	if !ok {
		acc = &turnAccumulator{}
		d.runs[runID] = acc
	}
	return acc
}

// deliverC2CApprovalPrompt 异步向私聊目标发送完整无截断的高危审批提示，仅在发送成功后解锁审批屏障。
func (s *Service) deliverC2CApprovalPrompt(ev core.StreamEvent, target channel.OutboundTarget) {
	s.deliverApprovalPrompt(ev, false, func(ctx context.Context, promptText string) error {
		return s.sendReply(ctx, target, promptText)
	})
}

// deliverGroupApprovalPrompt 异步以发起审批的智能体身份向群聊发送高危审批提示，仅在发送成功后解锁审批屏障。
func (s *Service) deliverGroupApprovalPrompt(ev core.StreamEvent) {
	s.deliverApprovalPrompt(ev, true, func(ctx context.Context, promptText string) error {
		return s.sendGroupAsAgent(ctx, ev.RoomID, ev.AgentID, ev.Speaker, promptText)
	})
}

func (s *Service) deliverApprovalPrompt(
	ev core.StreamEvent,
	isGroup bool,
	send func(ctx context.Context, promptText string) error,
) {
	if ev.Approval == nil {
		return
	}
	promptText := formatApprovalPrompt(ev, isGroup)
	if promptText == "" {
		return
	}
	slog.Info(
		"tool approval required",
		"roomId", ev.RoomID,
		"runId", ev.RunID,
		"agentId", ev.AgentID,
		"tool", ev.ToolName,
		"callId", ev.CallID,
		"shortId", ev.Approval.ShortID,
	)

	s.launchBG(func(_ context.Context) {
		sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
		defer cancel()

		if sendErr := send(sendCtx, promptText); sendErr != nil {
			slog.Error(
				"send approval prompt failed; keeping approval barrier closed",
				"roomId", ev.RoomID,
				"agentId", ev.AgentID,
				"callId", ev.CallID,
				"error", sendErr,
			)
			return
		}
		s.deps.Engine.MarkApprovalDelivered(ev.RoomID, ev.AgentID, ev.CallID)
	})
}

func formatApprovalPrompt(ev core.StreamEvent, isGroup bool) string {
	p := ev.Approval
	if p == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("高危工具调用确认")
	if p.ShortID != "" {
		fmt.Fprintf(&b, " [%s]", p.ShortID)
	}
	b.WriteByte('\n')
	if isGroup && ev.Speaker != "" {
		fmt.Fprintf(&b, "- 智能体: %s\n", ev.Speaker)
	}
	fmt.Fprintf(&b, "- 工具: %s\n", p.ToolName)
	if summary := strings.TrimSpace(p.Summary); summary != "" {
		fmt.Fprintf(&b, "- 摘要: %s\n", summary)
	}
	if reason := strings.TrimSpace(ev.Text); reason != "" {
		fmt.Fprintf(&b, "- 风险审核说明: %s\n", reason)
	}
	if preview := strings.TrimSpace(p.RawPreview); preview != "" {
		b.WriteString("- 完整载荷:\n")
		b.WriteString(preview)
		b.WriteByte('\n')
	}
	if !p.ExpiresAt.IsZero() {
		remain := max(time.Until(p.ExpiresAt).Round(time.Second), time.Second)
		fmt.Fprintf(&b, "- 超时时间: %s\n", remain)
	}
	if isGroup {
		if p.ShortID != "" {
			fmt.Fprintf(
				&b,
				"请 @我 回复 /y 放行，或 /n 拒绝（多待决项请附审批码：/y %s 或 /n %s）。",
				p.ShortID,
				p.ShortID,
			)
		} else {
			b.WriteString("请 @我 回复 /y 放行，或 /n 拒绝。")
		}
	} else {
		if p.ShortID != "" {
			fmt.Fprintf(
				&b,
				"请回复 /y 放行，或 /n 拒绝（多待决项请附审批码：/y %s 或 /n %s）。",
				p.ShortID,
				p.ShortID,
			)
		} else {
			b.WriteString("请回复 /y 放行，或 /n 拒绝。")
		}
	}
	return b.String()
}

func (s *Service) sendReply(ctx context.Context, target channel.OutboundTarget, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if s.deps.Channel.Name() == "qq" {
		for _, chunk := range channel.SplitChunks(trimmed, qq.MaxMessageRunes) {
			if err := s.deps.Channel.Send(ctx, target, chunk); err != nil {
				return err
			}
		}
		return nil
	}
	return s.deps.Channel.Send(ctx, target, trimmed)
}

func (s *Service) sendProactiveC2C(ctx context.Context, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	target := channel.OutboundTarget{
		Channel:  s.deps.Channel.Name(),
		TargetID: s.currentOwnerID(),
		IsGroup:  false,
	}
	if s.deps.QQPool != nil {
		target.BotID = s.deps.QQPool.PrimaryBotID()
	} else if s.deps.Channel.Name() == "console" {
		target.BotID = console.BotID
		target.TargetID = console.OwnerID
	}
	return s.sendReply(ctx, target, trimmed)
}

// sendGroupAsAgent 以指定智能体身份向群聊房间发送文本，被动回复链路耗尽时按当前配置决定是否回落主动消息。
func (s *Service) sendGroupAsAgent(
	ctx context.Context,
	roomID string,
	agentID string,
	agentName string,
	text string,
) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if s.deps.QQPool != nil {
		allowFallback := s.allowGroupProactiveFallback()
		return s.deps.QQPool.SendAsAgent(ctx, roomID, agentID, agentName, trimmed, allowFallback)
	}
	return s.deps.Channel.Send(ctx, channel.OutboundTarget{
		Channel:     s.deps.Channel.Name(),
		BotID:       console.BotID,
		TargetID:    roomID,
		GroupID:     roomID,
		IsGroup:     true,
		ReplyAnchor: console.BotID,
		AgentID:     agentID,
		AgentName:   agentName,
	}, trimmed)
}

func (s *Service) c2cStreamEnabled(botID string) bool {
	if s.deps.Channel.Name() == "console" {
		return true
	}
	snap := s.snapshot()
	if snap == nil {
		return true
	}
	if bot, ok := s.lookupQQBot(snap.QQ, botID); ok {
		return bot.Stream
	}
	return true
}

func (s *Service) streamParams(botID string) (time.Duration, int) {
	if s.deps.Channel.Name() == "console" {
		return consoleStreamMS, 0
	}
	interval := defaultStreamMS
	if snap := s.snapshot(); snap != nil {
		if bot, ok := s.lookupQQBot(snap.QQ, botID); ok && bot.StreamIntervalMS > 0 {
			interval = time.Duration(bot.StreamIntervalMS) * time.Millisecond
		}
	}
	return interval, qq.MaxMessageRunes
}

func (s *Service) lookupQQBot(qqCfg config.QQConfig, botID string) (config.QQBotConfig, bool) {
	if botID != "" {
		if bot, ok := qqCfg.BotByID(botID); ok {
			return bot, true
		}
	}
	if s.deps.QQPool != nil {
		if bot, ok := qqCfg.BotByID(s.deps.QQPool.PrimaryBotID()); ok {
			return bot, true
		}
	}
	enabled := qqCfg.EnabledBots()
	if len(enabled) > 0 {
		return enabled[0], true
	}
	return config.QQBotConfig{}, false
}

func (s *Service) allowGroupProactiveFallback() bool {
	if snap := s.snapshot(); snap != nil {
		return snap.QQ.AllowProactiveFallback
	}
	if s.deps.QQPool != nil {
		return s.deps.QQPool.AllowProactiveFallback()
	}
	return false
}

func (s *Service) snapshot() *config.Snapshot {
	if s.deps.Config == nil {
		return nil
	}
	return s.deps.Config.Get()
}

func (s *Service) currentOwnerID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerID
}

func (s *Service) launchBG(fn func(ctx context.Context)) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.bgWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.bgWG.Done()
		fn(s.runCtx)
	}()
}
