// Package daemon 提供多渠道薄入站路由、分渠道主人认证、多进程群聊协作防循环、斜杠控制与主动调度衔接。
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
	"unicode"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/channel/console"
	"praxis/internal/channel/qq"
	"praxis/internal/channel/telegram"
	"praxis/internal/config"
	"praxis/internal/engine"
	"praxis/internal/humanlike"
	"praxis/internal/mcp"
	"praxis/internal/memory"
	"praxis/internal/proactive"
	"praxis/internal/skill"
	"praxis/internal/storage/sqlite"
)

const (
	stateKeyTGOwnerID       = "tg_owner_id"
	stateKeyQQOwnerOpenID   = "qq_owner_openid"
	stateKeyLegacyQQOwnerID = "owner_openid"

	roomBindCodeTTL        = 10 * time.Minute
	outboundTimeout        = 30 * time.Second
	consoleStreamMS        = 60 * time.Millisecond
	defaultQQStreamMS      = 400 * time.Millisecond
	defaultTGStreamMS      = 600 * time.Millisecond
	defaultQQDebounce      = 1200 * time.Millisecond
	defaultTGDebounce      = 800 * time.Millisecond
	defaultGroupMaxBotHops = 5

	groupMaxHopsHint = "群内连续机器人讨论已达上限，请直接给出阶段性结论或向主人汇报，不要再 @ 其他机器人。"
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

// BotIdentityFunc 返回指定渠道运行期发现的机器人用户名（不含前导 @）。
type BotIdentityFunc func(channelName string) string

// Dependencies 定义守护路由层构造期注入的全部只读协作依赖。
type Dependencies struct {
	Config      *config.Holder
	DB          *sqlite.Database
	Memory      *memory.Store
	SkillStore  func() *skill.Store
	MCP         *mcp.Manager
	Engine      *engine.Engine
	Proactive   *proactive.Scheduler
	HumanLike   *humanlike.Service
	Channels    []channel.Channel
	BotIdentity BotIdentityFunc
	Reload      ReloadFunc
}

type roomBindTicket struct {
	roomID    string
	code      string
	expiresAt time.Time
}

type c2cDebounceState struct {
	buf   []channel.InboundMessage
	timer *time.Timer
	gen   uint64
}

type queuedSticker struct {
	fileName string
	data     []byte
}

// Service 是多消息渠道与核心运行时引擎之间的薄协调服务。
// channels 与 channelOrder 仅在构造期初始化后冻结，热路径可无锁读取。
// mu 仅保护主人配对状态、群绑定码、C2C 防抖定时器、群机器人连续跳数、待发贴纸与房间保序尾节点，持锁期间严禁执行 I/O 或引擎调用。
type Service struct {
	deps         Dependencies
	channels     map[string]channel.Channel
	channelOrder []string
	startedAt    time.Time

	runCtx    context.Context
	runCancel context.CancelFunc
	bgWG      sync.WaitGroup

	mu            sync.Mutex
	closing       bool
	owners        map[string]string
	pairingCodes  map[string]string
	roomBindCodes map[string]roomBindTicket
	c2cDebounce   map[string]*c2cDebounceState
	groupBotHops  map[string]int
	turnStickers  map[string]queuedSticker
	roomTail      map[string]chan struct{}
}

// NewService 构造常驻守护路由服务；构造后需调用 Init 完成主房间预热与分渠道主人初始化。
func NewService(deps Dependencies) *Service {
	channels := make(map[string]channel.Channel, len(deps.Channels))
	order := make([]string, 0, len(deps.Channels))
	for _, ch := range deps.Channels {
		if ch == nil {
			continue
		}
		name := ch.Name()
		if _, exists := channels[name]; exists {
			continue
		}
		channels[name] = ch
		order = append(order, name)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	return &Service{
		deps:          deps,
		channels:      channels,
		channelOrder:  order,
		startedAt:     time.Now(),
		runCtx:        runCtx,
		runCancel:     cancel,
		owners:        make(map[string]string),
		pairingCodes:  make(map[string]string),
		roomBindCodes: make(map[string]roomBindTicket),
		c2cDebounce:   make(map[string]*c2cDebounceState),
		groupBotHops:  make(map[string]int),
		turnStickers:  make(map[string]queuedSticker),
		roomTail:      make(map[string]chan struct{}),
	}
}

// QueueRoomSticker 为目标房间登记本轮待随回复送达的单张表情包图片（同轮重复调用覆盖为最新一张）。
func (s *Service) QueueRoomSticker(roomID, fileName string, data []byte) error {
	id := strings.TrimSpace(roomID)
	if id == "" {
		return errors.New("sticker room id is empty")
	}
	if len(data) == 0 {
		return errors.New("sticker image payload is empty")
	}
	copied := make([]byte, len(data))
	copy(copied, data)

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return errors.New("daemon service is shutting down")
	}
	s.turnStickers[id] = queuedSticker{
		fileName: fileName,
		data:     copied,
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) clearQueuedSticker(roomID string) {
	s.mu.Lock()
	delete(s.turnStickers, roomID)
	s.mu.Unlock()
}

func (s *Service) takeQueuedSticker(roomID string) (queuedSticker, bool) {
	s.mu.Lock()
	st, ok := s.turnStickers[roomID]
	if ok {
		delete(s.turnStickers, roomID)
	}
	s.mu.Unlock()
	return st, ok
}

// Init 预热主伴侣房间并初始化各启用渠道的主人身份或一次性配对码。
func (s *Service) Init(ctx context.Context) error {
	if _, err := s.deps.Engine.EnsureC2CRoom(ctx); err != nil {
		return err
	}
	return s.initOwners(ctx)
}

// PrintStartupBanner 向标准错误打印已启用渠道摘要及未绑定主人渠道的一次性 6 位配对码。
func (s *Service) PrintStartupBanner() {
	snap := s.snapshot()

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

	if len(s.channelOrder) == 1 && s.channelOrder[0] == "console" {
		fmt.Fprintf(
			os.Stderr,
			"[INFO] Praxis local console ready (agents=%d, model=%s). Type /help for controls.\n",
			agentCount,
			defaultModel,
		)
		return
	}

	fmt.Fprintf(
		os.Stderr,
		"[INFO] Praxis started (channels=%s, agents=%d, model=%s)\n",
		strings.Join(s.channelOrder, ","),
		agentCount,
		defaultModel,
	)

	for _, name := range s.channelOrder {
		if name == "console" {
			continue
		}
		if s.channelOwner(name) != "" {
			continue
		}
		code := s.pairingCodeFor(name)
		if code == "" {
			continue
		}
		label := channelDisplayName(name)
		fmt.Fprintf(
			os.Stderr,
			"[INFO] %s owner not bound yet. Send \"/bind %s\" to the bot in private chat.\n",
			label,
			code,
		)
	}
}

// Shutdown 停止所有挂起防抖定时器、取消后台投递并在 ctx 截止前排空在途协程。
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	for name, st := range s.c2cDebounce {
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(s.c2cDebounce, name)
	}
	clear(s.roomBindCodes)
	clear(s.groupBotHops)
	clear(s.turnStickers)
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

	if targetRoom == core.DefaultC2CRoomID {
		if _, ok := s.resolveProactiveC2CTarget(); !ok {
			slog.Info(
				"skipping scheduled job because no owner channel is bound yet",
				"schedule", job.Name,
			)
			return nil
		}
	}

	slog.Info(
		"scheduled job triggered",
		"scheduleId", job.ID,
		"name", job.Name,
		"targetRoom", targetRoom,
	)

	s.clearQueuedSticker(job.ID)
	defer s.clearQueuedSticker(job.ID)

	return s.deps.Engine.RunJob(ctx, job, func(deliverCtx context.Context, delivery engine.JobDelivery) error {
		sticker, hasSticker := s.takeQueuedSticker(job.ID)
		text := strings.TrimSpace(delivery.Text)
		if text == "" && delivery.Err != nil {
			text = fmt.Sprintf("定时任务「%s」执行失败：%s", job.Name, core.UserMessageOf(delivery.Err))
		}
		if text == "" && !hasSticker {
			return nil
		}
		if targetRoom == core.DefaultC2CRoomID {
			if text != "" {
				if err := s.sendProactiveC2C(deliverCtx, text); err != nil {
					return err
				}
			}
			if hasSticker {
				return s.sendProactiveC2CImage(deliverCtx, sticker.fileName, sticker.data)
			}
			return nil
		}
		if text != "" {
			if err := s.sendProactiveGroup(deliverCtx, targetRoom, text); err != nil {
				return err
			}
		}
		if hasSticker {
			return s.sendProactiveGroupImage(deliverCtx, targetRoom, sticker.fileName, sticker.data)
		}
		return nil
	})
}

// DispatchHeartbeat 供 proactive.Scheduler 回调，在 c2c-main 单协程邮箱内执行主动关怀判定与推送。
func (s *Service) DispatchHeartbeat(ctx context.Context, info proactive.HeartbeatInfo) (bool, error) {
	if _, ok := s.resolveProactiveC2CTarget(); !ok {
		return false, nil
	}
	s.clearQueuedSticker(core.DefaultC2CRoomID)
	defer s.clearQueuedSticker(core.DefaultC2CRoomID)

	out, err := s.deps.Engine.SubmitHeartbeat(ctx, engine.HeartbeatTick{
		Now:            info.Now,
		LastUserChatAt: info.LastUserChatAt,
		MinIdle:        info.MinIdle,
		Upcoming:       info.Upcoming,
		Deliver: func(deliverCtx context.Context, text string) error {
			sticker, hasSticker := s.takeQueuedSticker(core.DefaultC2CRoomID)
			if err := s.sendProactiveC2C(deliverCtx, text); err != nil {
				return err
			}
			if hasSticker {
				if imgErr := s.sendProactiveC2CImage(deliverCtx, sticker.fileName, sticker.data); imgErr != nil {
					slog.Warn("send heartbeat sticker failed", "error", imgErr)
				}
			}
			return nil
		},
	})
	if err != nil {
		return false, err
	}
	return out.Sent, nil
}

// dispatchTurn 按房间 FIFO 顺序在后台投递单智能体对话轮次。
func (s *Service) dispatchTurn(
	roomID string,
	speaker string,
	text string,
	extraHint string,
	target channel.OutboundTarget,
) {
	s.launchRoomOrdered(roomID, func(ctx context.Context) {
		s.runTurn(ctx, roomID, speaker, text, extraHint, target)
	})
}

// dispatchObserve 按房间 FIFO 顺序在后台落盘群聊旁观消息（零模型调用）。
func (s *Service) dispatchObserve(roomID string, msg engine.ObservedMessage) {
	s.launchRoomOrdered(roomID, func(ctx context.Context) {
		if err := s.deps.Engine.ObserveGroupMessage(ctx, roomID, msg); err != nil && ctx.Err() == nil {
			slog.Warn("observe group message failed", "roomId", roomID, "error", err)
		}
	})
}

// runTurn 在目标房间执行单智能体轮次，按渠道与群聊能力自动选择流式编辑或离散分段发送。
func (s *Service) runTurn(
	ctx context.Context,
	roomID string,
	speaker string,
	text string,
	extraHint string,
	target channel.OutboundTarget,
) {
	ch := s.channelByName(target.Channel)
	if ch == nil {
		slog.Warn("outbound channel not registered", "channel", target.Channel, "roomId", roomID)
		return
	}

	var (
		stream         *channel.ThrottledStream
		deferredStream bool
		hlCfg          config.HumanLikeConfig
	)
	if s.deps.HumanLike != nil {
		hlCfg = s.deps.HumanLike.Config()
	}
	useHumanBurst := !target.IsGroup &&
		target.Channel != "console" &&
		hlCfg.Enabled &&
		hlCfg.Delivery.Mode != config.HumanLikeDeliveryStream

	interval, maxRunes := s.streamParams(target.Channel)
	if useHumanBurst {
		deferredStream = s.streamEnabled(target)
	} else if s.streamEnabled(target) {
		stream = channel.NewThrottledStream(ctx, ch, target, interval, maxRunes)
	}

	display := &turnDisplay{
		svc:            s,
		target:         target,
		stream:         stream,
		deferredStream: deferredStream,
		streamCtx:      ctx,
		ch:             ch,
		streamInterval: interval,
		streamMaxRunes: maxRunes,
		deliveryCfg:    hlCfg.Delivery,
	}

	s.clearQueuedSticker(roomID)
	defer s.clearQueuedSticker(roomID)

	outcome, err := s.deps.Engine.SubmitUserTurn(ctx, roomID, engine.UserTurn{
		Speaker:         speaker,
		Text:            text,
		ExtraSystemHint: extraHint,
		OnEvent:         display.handleEvent,
	})
	stream = display.activeStream()

	// 群聊中选择 [PASS] 静默退场时仅关闭流控协程，不外发任何消息。
	if target.IsGroup && outcome.Passed && err == nil {
		s.clearQueuedSticker(roomID)
		s.closeSilentStream(stream)
		return
	}

	sticker, hasSticker := s.takeQueuedSticker(roomID)

	reply := display.fullText()
	if reply == "" {
		reply = strings.TrimSpace(outcome.Text)
	}

	var notice string
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, core.ErrCancelled) {
			notice = "已停止当前任务。"
		} else {
			notice = core.UserMessageOf(err)
		}
	} else if outcome.Outcome == core.OutcomeInterrupted {
		notice = "已停止当前任务。"
	}

	if notice != "" {
		if reply != "" {
			reply = reply + "\n\n" + notice
		} else {
			reply = notice
		}
	}

	sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
	defer cancel()

	if reply == "" {
		if hasSticker {
			s.closeSilentStream(stream)
			if imgErr := s.sendImage(sendCtx, target, sticker.fileName, sticker.data); imgErr != nil {
				slog.Warn(
					"send turn sticker failed",
					"channel", target.Channel,
					"roomId", roomID,
					"error", imgErr,
				)
			}
			return
		}
		if target.IsGroup {
			s.closeSilentStream(stream)
			return
		}
		reply = "（本轮未生成文本回复）"
	}

	if stream != nil {
		if finishErr := stream.Finish(sendCtx, reply); finishErr != nil {
			slog.Warn(
				"finish turn stream failed",
				"channel", target.Channel,
				"roomId", roomID,
				"error", finishErr,
			)
		}
	} else if useHumanBurst && !display.sawWorkTool() && notice == "" {
		maxBubbles := hlCfg.Delivery.MaxBubbles
		if target.Channel == "qq" {
			qqCap := 4
			if hasSticker {
				qqCap = 3
			}
			maxBubbles = min(maxBubbles, qqCap)
		}
		bubbles := humanlike.PlanBurst(reply, maxBubbles, hlCfg.Delivery)
		for _, bubble := range bubbles {
			if bubble.Delay > 0 && !s.waitTurnPause(ctx, bubble.Delay) {
				break
			}
			if sendErr := s.sendReply(sendCtx, target, bubble.Text); sendErr != nil {
				slog.Warn(
					"send burst bubble failed",
					"channel", target.Channel,
					"roomId", roomID,
					"error", sendErr,
				)
				break
			}
		}
	} else if sendErr := s.sendReply(sendCtx, target, reply); sendErr != nil {
		slog.Warn(
			"send turn reply failed",
			"channel", target.Channel,
			"roomId", roomID,
			"error", sendErr,
		)
	}

	if hasSticker {
		if useHumanBurst {
			_ = s.waitTurnPause(ctx, humanlike.StickerPause())
		}
		if imgErr := s.sendImage(sendCtx, target, sticker.fileName, sticker.data); imgErr != nil {
			slog.Warn(
				"send turn sticker failed",
				"channel", target.Channel,
				"roomId", roomID,
				"error", imgErr,
			)
		}
	}

	if !target.IsGroup && roomID == core.DefaultC2CRoomID && err == nil && s.deps.HumanLike != nil {
		s.deps.HumanLike.ObserveC2CTurn(s.runCtx, text, reply)
	}
}

func (s *Service) waitTurnPause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	case <-s.runCtx.Done():
		return false
	}
}

func (s *Service) closeSilentStream(stream *channel.ThrottledStream) {
	if stream == nil {
		return
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
	defer cancel()
	_ = stream.Finish(finishCtx, "")
}

type turnAccumulator struct {
	buf         strings.Builder
	turnHasText bool
}

func (a *turnAccumulator) beginTurn() {
	a.turnHasText = false
}

func (a *turnAccumulator) appendDelta(delta string) string {
	if a.buf.Len() == 0 {
		delta = strings.TrimLeftFunc(delta, unicode.IsSpace)
	}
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

// turnDisplay 投影单智能体多轮流式事件，支持在闲聊分条与技术流式之间按内容自动升级切换。
type turnDisplay struct {
	svc            *Service
	target         channel.OutboundTarget
	deferredStream bool
	streamCtx      context.Context
	ch             channel.Channel
	streamInterval time.Duration
	streamMaxRunes int
	deliveryCfg    config.HumanLikeDeliveryConfig

	mu          sync.Mutex
	stream      *channel.ThrottledStream
	hasWorkTool bool
	acc         turnAccumulator
}

func (d *turnDisplay) fullText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acc.text()
}

func (d *turnDisplay) activeStream() *channel.ThrottledStream {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stream
}

func (d *turnDisplay) sawWorkTool() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hasWorkTool
}

func (d *turnDisplay) handleEvent(ev core.StreamEvent) {
	switch ev.Kind {
	case core.EventTurnStarted:
		d.mu.Lock()
		d.acc.beginTurn()
		d.mu.Unlock()

	case core.EventTextDelta:
		d.mu.Lock()
		display := d.acc.appendDelta(ev.Text)
		if d.stream == nil && d.deferredStream && display != "" &&
			humanlike.ShouldStreamImmediate(display, d.deliveryCfg, d.hasWorkTool) {
			d.stream = channel.NewThrottledStream(
				d.streamCtx,
				d.ch,
				d.target,
				d.streamInterval,
				d.streamMaxRunes,
			)
		}
		stream := d.stream
		d.mu.Unlock()
		if stream != nil && display != "" {
			stream.Push(display)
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
		if isWorkToolName(ev.ToolName) {
			d.mu.Lock()
			d.hasWorkTool = true
			d.mu.Unlock()
		}

	case core.EventApprovalRequired:
		d.svc.deliverApprovalPrompt(ev, d.target)
	}
}

func isWorkToolName(name string) bool {
	switch name {
	case "sticker_send", "sticker_save",
		"memory_read", "memory_write", "memory_search", "memory_delete",
		"schedule_create", "schedule_list", "schedule_delete":
		return false
	default:
		return name != ""
	}
}

// deliverApprovalPrompt 异步向对应会话发送高危审批提示，仅在发送成功后解锁审批屏障。
func (s *Service) deliverApprovalPrompt(ev core.StreamEvent, target channel.OutboundTarget) {
	if ev.Approval == nil {
		return
	}
	botUsername := ""
	if target.IsGroup {
		botUsername = s.botUsername(target.Channel)
	}
	promptText := formatApprovalPrompt(ev, target.IsGroup, botUsername)
	if promptText == "" {
		return
	}
	slog.Info(
		"tool approval required",
		"channel", target.Channel,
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

		if sendErr := s.sendReply(sendCtx, target, promptText); sendErr != nil {
			slog.Error(
				"send approval prompt failed; keeping approval barrier closed",
				"channel", target.Channel,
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

func formatApprovalPrompt(ev core.StreamEvent, isGroup bool, botUsername string) string {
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
		mention := "@我"
		if botUsername != "" {
			mention = "@" + botUsername
		}
		if p.ShortID != "" {
			fmt.Fprintf(
				&b,
				"请发送 %s /y 放行，或 %s /n 拒绝（多待决项请附审批码：%s /y %s 或 %s /n %s）。",
				mention,
				mention,
				mention,
				p.ShortID,
				mention,
				p.ShortID,
			)
		} else {
			fmt.Fprintf(&b, "请发送 %s /y 放行，或 %s /n 拒绝。", mention, mention)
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
	ch := s.channelByName(target.Channel)
	if ch == nil {
		return fmt.Errorf("channel %q is not registered", target.Channel)
	}
	return ch.Send(ctx, target, trimmed)
}

func (s *Service) sendImage(
	ctx context.Context,
	target channel.OutboundTarget,
	fileName string,
	data []byte,
) error {
	if len(data) == 0 {
		return nil
	}
	ch := s.channelByName(target.Channel)
	if ch == nil {
		return fmt.Errorf("channel %q is not registered", target.Channel)
	}
	return ch.SendImage(ctx, target, fileName, data)
}

func (s *Service) resolveProactiveC2CTarget() (channel.OutboundTarget, bool) {
	if s.hasChannel("telegram") {
		if owner := s.channelOwner("telegram"); owner != "" {
			return channel.OutboundTarget{
				Channel:  "telegram",
				TargetID: owner,
				IsGroup:  false,
			}, true
		}
	}
	if s.hasChannel("qq") {
		if owner := s.channelOwner("qq"); owner != "" {
			return channel.OutboundTarget{
				Channel:  "qq",
				TargetID: owner,
				IsGroup:  false,
			}, true
		}
	}
	if s.hasChannel("console") {
		return channel.OutboundTarget{
			Channel:  "console",
			TargetID: console.OwnerID,
			IsGroup:  false,
		}, true
	}
	return channel.OutboundTarget{}, false
}

func (s *Service) sendProactiveC2C(ctx context.Context, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	target, ok := s.resolveProactiveC2CTarget()
	if !ok {
		return errors.New("no bound owner channel available for proactive c2c delivery")
	}
	return s.sendReply(ctx, target, trimmed)
}

func (s *Service) sendProactiveC2CImage(ctx context.Context, fileName string, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	target, ok := s.resolveProactiveC2CTarget()
	if !ok {
		return errors.New("no bound owner channel available for proactive c2c delivery")
	}
	return s.sendImage(ctx, target, fileName, data)
}

func (s *Service) resolveProactiveGroupTarget(ctx context.Context, roomID string) (channel.OutboundTarget, error) {
	bindings, err := s.deps.DB.ListRoomBindings(ctx, roomID)
	if err != nil {
		return channel.OutboundTarget{}, err
	}
	var chosen *core.RoomBinding
	for i := range bindings {
		b := &bindings[i]
		if !s.hasChannel(b.ChannelType) {
			continue
		}
		if b.ChannelType == "telegram" {
			chosen = b
			break
		}
		if chosen == nil {
			chosen = b
		}
	}
	if chosen != nil {
		return channel.OutboundTarget{
			Channel:  chosen.ChannelType,
			TargetID: chosen.ExternalChatID,
			GroupID:  chosen.ExternalChatID,
			IsGroup:  true,
		}, nil
	}
	if s.hasChannel("console") {
		return channel.OutboundTarget{
			Channel:  "console",
			TargetID: roomID,
			GroupID:  roomID,
			IsGroup:  true,
		}, nil
	}
	return channel.OutboundTarget{}, fmt.Errorf("no enabled group binding found for room %q", roomID)
}

func (s *Service) sendProactiveGroup(ctx context.Context, roomID, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	target, err := s.resolveProactiveGroupTarget(ctx, roomID)
	if err != nil {
		return err
	}
	return s.sendReply(ctx, target, trimmed)
}

func (s *Service) sendProactiveGroupImage(
	ctx context.Context,
	roomID string,
	fileName string,
	data []byte,
) error {
	if len(data) == 0 {
		return nil
	}
	target, err := s.resolveProactiveGroupTarget(ctx, roomID)
	if err != nil {
		return err
	}
	return s.sendImage(ctx, target, fileName, data)
}

func (s *Service) streamEnabled(target channel.OutboundTarget) bool {
	switch target.Channel {
	case "console":
		return true
	case "telegram":
		if snap := s.snapshot(); snap != nil {
			return snap.Telegram.Stream
		}
		return true
	case "qq":
		if target.IsGroup {
			return false
		}
		if snap := s.snapshot(); snap != nil {
			return snap.QQ.Stream
		}
		return true
	default:
		return false
	}
}

func (s *Service) streamParams(channelName string) (time.Duration, int) {
	snap := s.snapshot()
	switch channelName {
	case "console":
		return consoleStreamMS, 0
	case "telegram":
		interval := defaultTGStreamMS
		if snap != nil && snap.Telegram.StreamIntervalMS > 0 {
			interval = time.Duration(snap.Telegram.StreamIntervalMS) * time.Millisecond
		}
		return interval, telegram.MaxMessageRunes
	case "qq":
		interval := defaultQQStreamMS
		if snap != nil && snap.QQ.StreamIntervalMS > 0 {
			interval = time.Duration(snap.QQ.StreamIntervalMS) * time.Millisecond
		}
		return interval, qq.MaxMessageRunes
	default:
		return defaultQQStreamMS, 0
	}
}

func (s *Service) channelByName(name string) channel.Channel {
	return s.channels[name]
}

func (s *Service) hasChannel(name string) bool {
	_, ok := s.channels[name]
	return ok
}

func (s *Service) botUsername(channelName string) string {
	if s.deps.BotIdentity == nil {
		return ""
	}
	return s.deps.BotIdentity(channelName)
}

func (s *Service) snapshot() *config.Snapshot {
	if s.deps.Config == nil {
		return nil
	}
	return s.deps.Config.Get()
}

func (s *Service) groupMaxBotHops() int {
	if snap := s.snapshot(); snap != nil {
		return snap.Telegram.GroupMaxBotHops
	}
	return defaultGroupMaxBotHops
}

func (s *Service) groupBotHopsSnapshot(roomID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.groupBotHops[roomID]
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

// launchRoomOrdered 保证同一房间内的旁观落盘与对话轮次严格按入站 FIFO 顺序提交，不阻塞调用方。
func (s *Service) launchRoomOrdered(roomID string, fn func(ctx context.Context)) {
	nextDone := make(chan struct{})
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	prevDone := s.roomTail[roomID]
	s.roomTail[roomID] = nextDone
	s.bgWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer func() {
			close(nextDone)
			s.mu.Lock()
			if s.roomTail[roomID] == nextDone {
				delete(s.roomTail, roomID)
			}
			s.mu.Unlock()
			s.bgWG.Done()
		}()
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-s.runCtx.Done():
				return
			}
		}
		fn(s.runCtx)
	}()
}

func channelDisplayName(name string) string {
	switch name {
	case "telegram":
		return "Telegram"
	case "qq":
		return "QQ"
	case "console":
		return "Console"
	default:
		return name
	}
}
