// Package daemon 编排单文件常驻助手的生命周期、主人认证、消息防抖排队、快捷指令、流式回复与主动触达。
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/bootstrap"
	"praxis/internal/channel"
	"praxis/internal/channel/console"
	"praxis/internal/channel/qq"
	"praxis/internal/config"
	"praxis/internal/core/run"
	"praxis/internal/core/session"
	"praxis/internal/platform"
	"praxis/internal/proactive"
)

const (
	stateKeyActiveSession = "active_session_id"
	stateKeyOwnerOpenID   = "owner_openid"
	stateKeyGroupOwners   = "owner_group_members"
	stateKeyActiveModel   = "active_model_choice"
	groupBindCodeTTL      = 5 * time.Minute
	shutdownTimeout       = 30 * time.Second
	outboundTimeout       = 30 * time.Second
)

// Options 配置常驻守护服务的启动目录、日志输出与可选通道覆盖。
type Options struct {
	DataDir      string
	ForceConsole bool
	LogToStderr  bool
	Channel      channel.Channel
}

type workKind uint8

const (
	workUserMessage workKind = iota + 1
	workScheduled
)

type queuedWork struct {
	kind        workKind
	targetID    string
	replyAnchor string
	prompt      string
	extraSystem string
	schedule    proactive.Schedule
	done        chan error
}

type pendingApproval struct {
	sessionID string
	agentID   string
	runID     string
	callID    string
	toolName  string
}

type runOutcome struct {
	text    string
	errText string
}

type runTracker struct {
	sessionID   string
	agentID     string
	targetID    string
	replyAnchor string
	stream      *channel.ThrottledStream
	done        chan runOutcome

	mu          sync.Mutex
	runID       string
	textBuf     strings.Builder
	finalText   string
	toolStatus  string
	pending     *pendingApproval
	finished    bool
}

// Service 是常驻个人 AI 助手的唯一业务编排所有者。
// mu 仅保护内存状态切换与队列元数据，严禁持锁执行网络 I/O、磁盘写盘或模型调用。
type Service struct {
	rt        *bootstrap.Runtime
	ch        channel.Channel
	lock      *platform.InstanceLock
	startedAt time.Time

	runCtx    context.Context
	runCancel context.CancelFunc
	bgWG      sync.WaitGroup

	mu                 sync.Mutex
	closing            bool
	activeSess         *session.Session
	currentModel       core.ModelChoice
	ownerID            string
	pairingCode        string
	groupOwners        map[string]string
	configGroupMembers map[string]bool
	groupBindCode      string
	groupBindExpiry    time.Time
	debounceBuf        []channel.InboundMessage
	debounceTimer      *time.Timer
	queue              []queuedWork
	workerRunning      bool
	activeTrack        *runTracker

	closeOnce sync.Once
	closeErr  error
}

// Open 初始化单实例锁、运行时装配、活跃主会话、默认模型与消息通道。
func Open(ctx context.Context, opts Options) (*Service, error) {
	root, err := config.ResolveDataRoot(opts.DataDir)
	if err != nil {
		return nil, err
	}
	lock, err := platform.AcquireInstanceLock(root.LockFile)
	if err != nil {
		return nil, err
	}

	parentCtx, parentCancel := context.WithCancel(context.Background())
	svc := &Service{
		lock:      lock,
		startedAt: time.Now(),
		runCtx:    parentCtx,
		runCancel: parentCancel,
	}

	rt, err := bootstrap.Assemble(ctx, bootstrap.Options{
		DataDir:           opts.DataDir,
		LogToStderr:       opts.LogToStderr,
		Emitter:           svc.onEvent,
		BuildSystemPrompt: svc.buildSystemPrompt,
		RunScheduled:      svc.ExecuteScheduled,
		RunHeartbeat:      svc.ExecuteHeartbeat,
	})
	if err != nil {
		parentCancel()
		_ = lock.Release()
		return nil, err
	}
	svc.rt = rt

	ch, err := selectChannel(opts, rt)
	if err != nil {
		parentCancel()
		_ = rt.CloseResources(context.Background())
		_ = lock.Release()
		return nil, err
	}
	svc.ch = ch

	svc.currentModel = resolveInitialModel(ctx, rt)

	if err := svc.initOwner(ctx); err != nil {
		parentCancel()
		_ = rt.CloseResources(context.Background())
		_ = lock.Release()
		return nil, err
	}

	sess, err := svc.loadOrCreateSession(ctx)
	if err != nil {
		parentCancel()
		_ = rt.CloseResources(context.Background())
		_ = lock.Release()
		return nil, err
	}
	svc.activeSess = sess
	return svc, nil
}

// Run 启动主动触达引擎与消息通道，阻塞直至 ctx 取消或通道返回致命错误。
func (s *Service) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.printStartupBanner()

	var proactiveWG sync.WaitGroup
	proactiveWG.Go(func() {
		_ = s.rt.Proactive.Run(runCtx)
	})

	chErr := s.ch.Run(runCtx, s.HandleInbound)
	cancel()
	proactiveWG.Wait()
	return chErr
}

// Close 在共享预算内停运主子任务、排空后台协程、关闭会话与底层存储并释放单实例锁。
func (s *Service) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		budget, cancel := context.WithTimeout(ctx, shutdownTimeout)
		defer cancel()

		s.mu.Lock()
		s.closing = true
		if s.debounceTimer != nil {
			s.debounceTimer.Stop()
			s.debounceTimer = nil
		}
		s.debounceBuf = nil
		pendingQueue := s.queue
		s.queue = nil
		sess := s.activeSess
		s.mu.Unlock()

		for _, item := range pendingQueue {
			if item.done != nil {
				item.done <- context.Canceled
			}
		}

		s.runCancel()
		var errs []error
		if err := s.rt.Coordinator.Shutdown(budget); err != nil {
			errs = append(errs, err)
		}
		s.bgWG.Wait()
		if sess != nil {
			if err := sess.Close(budget, nil); err != nil {
				errs = append(errs, err)
			}
		}
		if err := s.rt.CloseResources(budget); err != nil {
			errs = append(errs, err)
		}
		if err := s.lock.Release(); err != nil {
			errs = append(errs, err)
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// HandleInbound 处理来自任意渠道的单条入站消息：认证主人、分发快路径指令/审批，其余进入防抖队列。
func (s *Service) HandleInbound(msg channel.InboundMessage) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}

	// 1. 主人身份绑定与白名单校验。
	if !s.authorizeSender(msg, text) {
		return
	}

	// 刷新主人最近发言时间，供主动关怀静默间隔判定使用。
	_ = s.rt.Database.SetDaemonState(context.Background(), proactive.StateKeyLastUserChatAt, time.Now().UTC().Format(time.RFC3339))

	// 2. 待审批快路径：不经防抖与忙态队列，直接裁决当前挂起的高风险工具。
	if s.tryHandleApprovalReply(msg, text) {
		return
	}

	// 3. 快捷斜杠指令快路径（/stop、/new、/cd、/model、/mode、/compact、/schedules、/status、/help）。
	if strings.HasPrefix(text, "/") {
		s.launchBG(func(ctx context.Context) {
			s.handleCommand(ctx, msg, text)
		})
		return
	}

	// 4. 普通聊天消息：终端交互或防抖为 0 时直入队列，QQ 通道按防抖窗合并连发短消息。
	targetID := replyTargetOf(msg)
	debounce := s.debounceDuration(msg)
	if debounce <= 0 {
		s.enqueueWork(queuedWork{
			kind:        workUserMessage,
			targetID:    targetID,
			replyAnchor: msg.ReplyAnchor,
			prompt:      text,
		})
		return
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	var flushPrev []channel.InboundMessage
	if len(s.debounceBuf) > 0 && replyTargetOf(s.debounceBuf[0]) != targetID {
		flushPrev = s.debounceBuf
		s.debounceBuf = nil
	}
	s.debounceBuf = append(s.debounceBuf, msg)
	if s.debounceTimer != nil {
		s.debounceTimer.Reset(debounce)
	} else {
		s.debounceTimer = time.AfterFunc(debounce, s.flushDebounce)
	}
	s.mu.Unlock()

	if len(flushPrev) > 0 {
		s.enqueueDebouncedBatch(flushPrev)
	}
}

func (s *Service) flushDebounce() {
	s.mu.Lock()
	if s.closing || len(s.debounceBuf) == 0 {
		s.debounceBuf = nil
		s.debounceTimer = nil
		s.mu.Unlock()
		return
	}
	batch := s.debounceBuf
	s.debounceBuf = nil
	s.debounceTimer = nil
	s.mu.Unlock()

	s.enqueueDebouncedBatch(batch)
}

func (s *Service) enqueueDebouncedBatch(batch []channel.InboundMessage) {
	lines := make([]string, 0, len(batch))
	for _, m := range batch {
		if t := strings.TrimSpace(m.Text); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return
	}
	last := batch[len(batch)-1]
	s.enqueueWork(queuedWork{
		kind:        workUserMessage,
		targetID:    replyTargetOf(last),
		replyAnchor: last.ReplyAnchor,
		prompt:      strings.Join(lines, "\n"),
	})
}

func replyTargetOf(msg channel.InboundMessage) string {
	if msg.ReplyTarget != "" {
		return msg.ReplyTarget
	}
	return msg.SenderID
}

func (s *Service) enqueueWork(item queuedWork) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		if item.done != nil {
			item.done <- context.Canceled
		}
		return
	}
	s.queue = append(s.queue, item)
	if s.workerRunning {
		s.mu.Unlock()
		return
	}
	s.workerRunning = true
	s.mu.Unlock()

	s.launchBG(s.drainQueue)
}

func (s *Service) drainQueue(ctx context.Context) {
	for {
		s.mu.Lock()
		if s.closing || len(s.queue) == 0 {
			s.workerRunning = false
			s.mu.Unlock()
			return
		}
		item := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()

		err := s.executeWork(ctx, item)
		if item.done != nil {
			item.done <- err
		}
	}
}

func (s *Service) executeWork(ctx context.Context, item queuedWork) error {
	s.mu.Lock()
	sess := s.activeSess
	model := s.currentModel
	s.mu.Unlock()

	if sess == nil {
		return errors.New("no active session")
	}
	if model.ProviderID == "" || model.ModelID == "" {
		msg := fmt.Sprintf(
			"尚未配置可用模型。请编辑 %s 和 %s 添加至少一个模型与密钥后重启 Praxis。",
			s.rt.Root.ModelsFile,
			s.rt.Root.AuthFile,
		)
		_ = s.sendText(ctx, item.targetID, msg, item.replyAnchor)
		return errors.New("model not configured")
	}

	release, err := sess.Acquire()
	if err != nil {
		return err
	}
	defer release()

	var stream *channel.ThrottledStream
	if item.kind == workUserMessage {
		interval := time.Duration(s.rt.Config.Channels.QQ.StreamIntervalMS) * time.Millisecond
		if s.ch.Name() == "console" {
			interval = 60 * time.Millisecond
		}
		stream = channel.NewThrottledStream(ctx, s.ch, item.targetID, item.replyAnchor, interval)
	}

	track := &runTracker{
		sessionID:   sess.ID(),
		agentID:     sess.Primary().ID(),
		targetID:    item.targetID,
		replyAnchor: item.replyAnchor,
		stream:      stream,
		done:        make(chan runOutcome, 1),
	}

	s.mu.Lock()
	s.activeTrack = track
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.activeTrack == track {
			s.activeTrack = nil
		}
		s.mu.Unlock()
	}()

	slog.Info(
		"run starting",
		"sessionId", sess.ID(),
		"model", formatModelSpec(model),
		"promptPreview", singleLinePreview(item.prompt, 48),
	)
	res, err := s.rt.Coordinator.StartMainRun(ctx, sess, run.StartMainRunRequest{
		Prompt:            item.prompt,
		Model:             model,
		ExtraSystemPrompt: item.extraSystem,
	})
	if err != nil {
		errText := formatUserError(err)
		if stream != nil {
			_ = stream.Finish(ctx, errText)
		} else {
			_ = s.sendText(ctx, item.targetID, errText, item.replyAnchor)
		}
		return err
	}

	track.mu.Lock()
	track.runID = res.RunID
	track.mu.Unlock()

	var outcome runOutcome
	select {
	case outcome = <-track.done:
	case <-ctx.Done():
		if stream != nil {
			_ = stream.Finish(context.Background(), "")
		}
		return ctx.Err()
	}

	reply := strings.TrimSpace(outcome.text)
	if outcome.errText != "" {
		if reply != "" {
			reply = reply + "\n\n" + outcome.errText
		} else {
			reply = outcome.errText
		}
	}
	if reply == "" {
		reply = "（本轮未生成文本回复）"
	}

	sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
	defer cancel()
	if stream != nil {
		return stream.Finish(sendCtx, reply)
	}
	return s.ch.Send(sendCtx, item.targetID, reply, item.replyAnchor)
}

func (s *Service) onEvent(ev core.Event) {
	s.mu.Lock()
	track := s.activeTrack
	s.mu.Unlock()
	if track == nil || ev.Source.SessionID != track.sessionID {
		return
	}
	if ev.Source.AgentID != "" && ev.Source.AgentID != track.agentID {
		return
	}

	track.mu.Lock()
	if track.runID == "" && ev.Source.RunID != "" {
		track.runID = ev.Source.RunID
	}
	if track.runID != "" && ev.Source.RunID != "" && ev.Source.RunID != track.runID {
		track.mu.Unlock()
		return
	}

	switch payload := ev.Payload.(type) {
	case core.TextDelta:
		track.textBuf.WriteString(payload.Text)
		track.toolStatus = ""
		display := track.textBuf.String()
		stream := track.stream
		track.mu.Unlock()
		if stream != nil {
			stream.Push(display)
		}
		return

	case core.ToolCall:
		slog.Info("tool call", "runId", ev.Source.RunID, "tool", payload.Name)
		if track.textBuf.Len() == 0 {
			track.toolStatus = fmt.Sprintf("正在准备调用 `%s`...", payload.Name)
			display := track.toolStatus
			stream := track.stream
			track.mu.Unlock()
			if stream != nil {
				stream.Push(display)
			}
			return
		}
		track.mu.Unlock()
		return

	case core.ToolStarted:
		if track.textBuf.Len() == 0 && track.toolStatus != "" {
			display := strings.Replace(track.toolStatus, "正在准备调用", "正在执行", 1)
			track.toolStatus = display
			stream := track.stream
			track.mu.Unlock()
			if stream != nil {
				stream.Push(display)
			}
			return
		}
		track.mu.Unlock()
		return

	case core.ToolResult:
		hasErr := payload.Error != nil
		var durationMS int64
		if payload.Timing != nil {
			durationMS = payload.Timing.DurationMS
		}
		slog.Info("tool finished", "runId", ev.Source.RunID, "tool", payload.Name, "ok", !hasErr, "durationMs", durationMS)
		track.mu.Unlock()
		return

	case core.ModelRequestEnded:
		if payload.Status != core.ModelRequestStatusCompleted {
			code := ""
			if payload.Error != nil {
				code = payload.Error.Code
			}
			slog.Warn("model request ended", "runId", ev.Source.RunID, "stage", payload.Stage, "status", payload.Status, "retry", payload.RetryCount, "code", code)
		}
		track.mu.Unlock()
		return

	case core.ToolApprovalRequired:
		slog.Info("tool approval required", "runId", ev.Source.RunID, "tool", payload.Name, "callId", payload.CallID)
		runID := ev.Source.RunID
		if runID == "" {
			runID = track.runID
		}
		track.pending = &pendingApproval{
			sessionID: ev.Source.SessionID,
			agentID:   ev.Source.AgentID,
			runID:     runID,
			callID:    payload.CallID,
			toolName:  payload.Name,
		}
		targetID := track.targetID
		anchor := track.replyAnchor
		track.mu.Unlock()
		s.launchBG(func(ctx context.Context) {
			_ = s.sendText(ctx, targetID, formatApprovalPrompt(payload), anchor)
		})
		return

	case core.ToolApprovalResolved:
		if track.pending != nil && track.pending.callID == payload.CallID {
			track.pending = nil
		}
		track.mu.Unlock()
		return

	case core.HistoryAppended:
		for _, entry := range payload.Entries {
			if entry.Kind == core.HistoryKindMessage && entry.Message != nil && entry.Message.Role == core.MessageRoleAssistant {
				var sb strings.Builder
				for _, block := range entry.Message.Content {
					if block.Kind == core.ContentBlockText {
						sb.WriteString(block.Text)
					}
				}
				if sb.Len() > 0 {
					track.finalText = sb.String()
				}
			}
		}
		track.mu.Unlock()
		return

	case core.TurnStarted:
		// 新回合开始时清空上一轮工具前的临时增量缓冲，防止多轮思考文本拼接错乱。
		track.textBuf.Reset()
		track.mu.Unlock()
		return

	case core.RunNotStarted:
		if !track.finished {
			track.finished = true
			track.done <- runOutcome{errText: formatFailure(payload.Error)}
		}
		track.mu.Unlock()
		return

	case core.RunEnded:
		if !track.finished {
			track.finished = true
			final := track.finalText
			if final == "" {
				final = track.textBuf.String()
			}
			var errText string
			switch payload.Outcome {
			case core.RunOutcomeInterrupted:
				errText = "已停止当前任务。"
			case core.RunOutcomeFailed:
				if payload.Error != nil {
					errText = formatFailure(*payload.Error)
				} else {
					errText = "任务执行失败。"
				}
			}
			slog.Info(
				"run ended",
				"runId", ev.Source.RunID,
				"outcome", payload.Outcome,
				"turns", payload.Run.Turns,
				"toolCalls", payload.Run.ToolCalls,
				"durationMs", payload.DurationMS,
				"replyChars", len([]rune(final)),
			)
			track.done <- runOutcome{text: final, errText: errText}
		}
		track.mu.Unlock()
		return

	case core.RunExitedUncommitted:
		if !track.finished {
			track.finished = true
			final := track.finalText
			if final == "" {
				final = track.textBuf.String()
			}
			track.done <- runOutcome{
				text:    final,
				errText: "任务已结束，但历史保存失败（请检查磁盘空间与权限）。",
			}
		}
		track.mu.Unlock()
		return
	}

	track.mu.Unlock()
}

func (s *Service) buildSystemPrompt(workDir string) string {
	loc := s.rt.Config.Settings.Proactive.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)

	var sb strings.Builder
	sb.WriteString(s.rt.Config.Agents.Primary().Instructions)
	sb.WriteString("\n\n## Runtime Environment\n")
	fmt.Fprintf(&sb, "- Local time: %s (%s)\n", now.Format("2006-01-02 15:04 MST"), now.Weekday().String())
	fmt.Fprintf(&sb, "- Active channel: %s\n", s.ch.Name())
	fmt.Fprintf(&sb, "- Current working directory: %s\n", workDir)

	if profile := s.rt.Memory.PromptProfile(); profile != "" {
		sb.WriteString("\n## Persistent User Profile (memory/profile.md)\n")
		sb.WriteString(profile)
		sb.WriteString("\n")
	}
	return sb.String()
}

func (s *Service) authorizeSender(msg channel.InboundMessage, text string) bool {
	if s.ch.Name() == "console" {
		return true
	}
	if msg.GroupID != "" {
		return s.authorizeGroupSender(msg, text)
	}

	s.mu.Lock()
	owner := s.ownerID
	code := s.pairingCode
	s.mu.Unlock()

	if owner != "" {
		if msg.SenderID != owner {
			slog.Warn("ignored message from unauthorized sender", "channel", msg.Channel)
			return false
		}
		return true
	}

	// 尚未绑定主人时，仅接受精确匹配一次性配对码的 /bind 指令。
	fields := strings.Fields(text)
	if len(fields) == 2 && strings.EqualFold(fields[0], "/bind") && code != "" && fields[1] == code {
		if err := s.rt.Database.SetDaemonState(context.Background(), stateKeyOwnerOpenID, msg.SenderID); err != nil {
			slog.Error("persist owner binding failed", "error", err)
			return false
		}
		s.mu.Lock()
		s.ownerID = msg.SenderID
		s.pairingCode = ""
		s.mu.Unlock()
		slog.Info("bound sole owner via pairing code", "channel", msg.Channel)
		s.launchBG(func(ctx context.Context) {
			_ = s.sendText(ctx, replyTargetOf(msg), "主人绑定成功，以后这里只响应你本人。直接和我聊天就好，发送 /help 查看快捷指令。", msg.ReplyAnchor)
		})
		return false
	}
	slog.Warn("ignored message before owner binding", "channel", msg.Channel)
	return false
}

func (s *Service) authorizeGroupSender(msg channel.InboundMessage, text string) bool {
	s.mu.Lock()
	boundMember := s.groupOwners[msg.GroupID]
	cfgAllowed := s.configGroupMembers[msg.SenderID]
	bindCode := s.groupBindCode
	bindExpiry := s.groupBindExpiry
	pairCode := s.pairingCode
	hasC2COwner := s.ownerID != ""
	s.mu.Unlock()

	if (boundMember != "" && msg.SenderID == boundMember) || cfgAllowed {
		return true
	}

	fields := strings.Fields(text)
	matchedGroupCode := len(fields) == 2 &&
		strings.EqualFold(fields[0], "/bindgroup") &&
		bindCode != "" &&
		time.Now().Before(bindExpiry) &&
		fields[1] == bindCode
	matchedInitialCode := !hasC2COwner &&
		len(fields) == 2 &&
		(strings.EqualFold(fields[0], "/bind") || strings.EqualFold(fields[0], "/bindgroup")) &&
		pairCode != "" &&
		fields[1] == pairCode

	if matchedGroupCode || matchedInitialCode {
		s.mu.Lock()
		if s.groupOwners == nil {
			s.groupOwners = make(map[string]string)
		}
		s.groupOwners[msg.GroupID] = msg.SenderID
		encoded, err := json.Marshal(s.groupOwners)
		if matchedGroupCode {
			s.groupBindCode = ""
			s.groupBindExpiry = time.Time{}
		}
		s.mu.Unlock()
		if err != nil {
			slog.Error("encode group owner binding failed", "error", err)
			return false
		}
		if err := s.rt.Database.SetDaemonState(context.Background(), stateKeyGroupOwners, string(encoded)); err != nil {
			slog.Error("persist group owner binding failed", "error", err)
			return false
		}
		slog.Info("bound sole owner for qq group", "groupOpenId", msg.GroupID)
		s.launchBG(func(ctx context.Context) {
			_ = s.sendText(ctx, replyTargetOf(msg), "群内主人绑定成功，以后本群只响应你本人的 @ 消息。", msg.ReplyAnchor)
		})
		return false
	}

	slog.Warn(
		"ignored group message from unauthorized member (send /bindgroup in private chat to bind yourself in this group)",
		"groupOpenId", msg.GroupID,
		"memberOpenId", msg.SenderID,
	)
	return false
}

func (s *Service) initOwner(ctx context.Context) error {
	s.groupOwners = make(map[string]string)
	s.configGroupMembers = make(map[string]bool)
	for _, memberID := range s.rt.Config.Channels.QQ.OwnerMemberOpenIDs {
		s.configGroupMembers[memberID] = true
	}
	if savedGroups, ok, err := s.rt.Database.GetDaemonState(ctx, stateKeyGroupOwners); err == nil && ok && savedGroups != "" {
		var parsed map[string]string
		if json.Unmarshal([]byte(savedGroups), &parsed) == nil && parsed != nil {
			s.groupOwners = parsed
		}
	}

	if s.ch.Name() == "console" {
		s.ownerID = console.OwnerID
		return nil
	}
	if cfgOwner := strings.TrimSpace(s.rt.Config.Channels.QQ.OwnerOpenID); cfgOwner != "" {
		s.ownerID = cfgOwner
		return nil
	}
	saved, ok, err := s.rt.Database.GetDaemonState(ctx, stateKeyOwnerOpenID)
	if err != nil {
		return err
	}
	if ok && strings.TrimSpace(saved) != "" {
		s.ownerID = strings.TrimSpace(saved)
		return nil
	}
	code, err := generatePairingCode()
	if err != nil {
		return err
	}
	s.pairingCode = code
	return nil
}

func (s *Service) loadOrCreateSession(ctx context.Context) (*session.Session, error) {
	if savedID, ok, err := s.rt.Database.GetDaemonState(ctx, stateKeyActiveSession); err == nil && ok && savedID != "" {
		if meta, err := s.rt.Database.GetSession(ctx, savedID); err == nil && meta.State == core.SessionActive {
			return s.openSession(ctx, meta)
		}
	}
	if meta, err := s.rt.Database.GetLatestActiveSession(ctx); err == nil {
		_ = s.rt.Database.SetDaemonState(ctx, stateKeyActiveSession, meta.ID)
		return s.openSession(ctx, meta)
	}
	return s.createAndOpenSession(ctx, s.rt.Config.Settings.WorkDir, nil)
}

func (s *Service) createAndOpenSession(
	ctx context.Context,
	workDir string,
	approvalMode *core.ApprovalMode,
) (*session.Session, error) {
	meta := core.NewSession(platform.NewSessionID(), workDir, time.Now().UTC())
	meta.ApprovalMode = approvalMode
	if err := s.rt.Database.CreateSession(ctx, meta); err != nil {
		return nil, err
	}
	sess, err := s.openSession(ctx, meta)
	if err != nil {
		return nil, err
	}
	_ = s.rt.Database.SetDaemonState(ctx, stateKeyActiveSession, meta.ID)
	return sess, nil
}

func (s *Service) openSession(ctx context.Context, meta core.Session) (*session.Session, error) {
	sess := session.New(meta.ID, meta.WorkDir, s.rt.Session)
	if _, err := sess.Open(ctx, meta); err != nil {
		return nil, err
	}
	return sess, nil
}

func (s *Service) debounceDuration(msg channel.InboundMessage) time.Duration {
	if msg.Interactive || s.ch.Name() == "console" {
		return 0
	}
	return time.Duration(s.rt.Config.Channels.QQ.DebounceMS) * time.Millisecond
}

func (s *Service) sendText(ctx context.Context, targetID, text, replyAnchor string) error {
	sendCtx, cancel := context.WithTimeout(ctx, outboundTimeout)
	defer cancel()
	return s.ch.Send(sendCtx, targetID, text, replyAnchor)
}

func (s *Service) launchBG(fn func(context.Context)) {
	s.bgWG.Go(func() {
		fn(s.runCtx)
	})
}

func (s *Service) printStartupBanner() {
	fmt.Fprintf(os.Stderr, "[INFO] Praxis daemon started (channel=%s, data=%s)\n", s.ch.Name(), s.rt.Root.Root)
	if s.currentModel.ModelID == "" {
		fmt.Fprintf(os.Stderr, "[WARN] No model configured yet. Edit %s and %s.\n", s.rt.Root.ModelsFile, s.rt.Root.AuthFile)
	} else {
		fmt.Fprintf(os.Stderr, "[INFO] Active model: %s/%s\n", s.currentModel.ProviderID, s.currentModel.ModelID)
	}
	if s.pairingCode != "" {
		fmt.Fprintf(os.Stderr, "[INFO] Owner not bound yet. Send \"/bind %s\" to your QQ bot to bind yourself as the sole owner.\n", s.pairingCode)
	}
}

func selectChannel(opts Options, rt *bootstrap.Runtime) (channel.Channel, error) {
	if opts.Channel != nil {
		return opts.Channel, nil
	}
	if opts.ForceConsole {
		return console.New(os.Stdin, os.Stdout), nil
	}
	qqCfg := rt.Config.Channels.QQ
	if qqCfg.Enabled {
		return qq.New(qq.Config{
			AppID:        qqCfg.AppID,
			ClientSecret: qqCfg.ClientSecret,
			Stream:       qqCfg.Stream,
			Markdown:     qqCfg.Markdown,
			Sandbox:      qqCfg.Sandbox,
		}, rt.HTTPClient), nil
	}
	return console.New(os.Stdin, os.Stdout), nil
}

func resolveInitialModel(ctx context.Context, rt *bootstrap.Runtime) core.ModelChoice {
	if saved, ok, err := rt.Database.GetDaemonState(ctx, stateKeyActiveModel); err == nil && ok && saved != "" {
		if choice, ok := parseModelSpec(saved); ok {
			if _, err := rt.Config.Catalog.Get(choice); err == nil {
				return choice
			}
		}
	}
	def := rt.Config.Catalog.DefaultModel()
	if def.ProviderID != "" && def.ModelID != "" {
		return def.DefaultChoice()
	}
	return core.ModelChoice{}
}

func generatePairingCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "", fmt.Errorf("generate pairing code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()+100000), nil
}

func formatApprovalPrompt(req core.ToolApprovalRequired) string {
	var sb strings.Builder
	sb.WriteString("[需要确认操作]\n")
	fmt.Fprintf(&sb, "工具: %s\n", req.Name)
	input := truncateRunes(strings.TrimSpace(req.Input), 300)
	fmt.Fprintf(&sb, "参数: %s\n", input)
	if req.AIRiskReason != "" {
		fmt.Fprintf(&sb, "风险提示: %s\n", req.AIRiskReason)
	}
	sb.WriteString("请直接回复「同意」放行，或回复「拒绝」取消。")
	return sb.String()
}

func truncateRunes(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "..."
}

func singleLinePreview(text string, maxRunes int) string {
	return truncateRunes(strings.Join(strings.Fields(text), " "), maxRunes)
}

func formatFailure(f core.Failure) string {
	switch core.ErrorCode(f.Code) {
	case core.ErrModelNotConfigured:
		return "当前所选模型未配置或不可用，请用 /model 查看可用模型。"
	case core.ErrExecutionTimeout:
		return "模型或工具请求超时，请稍后重试。"
	case core.ErrExecutionProviderError:
		if status, ok := f.Params[core.ErrParamHTTPStatus]; ok {
			return fmt.Sprintf("上游模型服务异常（HTTP %v），请稍后重试或检查密钥/额度。", status)
		}
		return "上游模型服务暂时不可用，请稍后重试。"
	case core.ErrExecutionResourceLimit:
		return "当前对话上下文超出所选模型上限，请发送 /compact 或 /new 后继续。"
	case core.ErrRequestCanceled, core.ErrExecutionCancelled:
		return "任务已中止。"
	case core.ErrInputRejected:
		if msg, ok := f.Params[core.ErrParamMessage].(string); ok && msg != "" {
			return msg
		}
		return "输入未通过检查。"
	default:
		return fmt.Sprintf("执行失败（%s）。", f.Code)
	}
}

func formatUserError(err error) string {
	if appErr, ok := errors.AsType[*core.Error](err); ok && appErr != nil {
		return formatFailure(appErr.Failure())
	}
	return "请求处理失败，请查看运行日志。"
}
