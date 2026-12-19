package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/channel/console"
	"praxis/internal/channel/qq"
)

// HandleInbound 是全渠道统一入站入口：执行主人认证与房间绑定 -> 锚点采集 -> 斜杠/审批快路径 -> 防抖或群去重 -> 引擎投递。
func (s *Service) HandleInbound(msg channel.InboundMessage) {
	if msg.IsGroup {
		s.handleGroupInbound(msg)
		return
	}
	s.handleC2CInbound(msg)
}

func (s *Service) handleC2CInbound(msg channel.InboundMessage) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = attachmentFallbackText(msg.Attachments)
	}
	if text == "" {
		return
	}
	msg.Text = text

	if !s.authorizeC2C(msg, text) {
		return
	}

	s.recordOwnerActivity()

	roomID := core.DefaultC2CRoomID
	if strings.HasPrefix(text, "/") {
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, false, msg, text)
		})
		return
	}

	debounce := s.c2cDebounceDuration(msg)
	if debounce <= 0 {
		s.dispatchUserTurn(roomID, false, text, nil, msg.ReplyTo())
		return
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.c2cDebounceBuf = append(s.c2cDebounceBuf, msg)
	s.c2cDebounceGen++
	gen := s.c2cDebounceGen
	if s.c2cDebounceTimer != nil {
		s.c2cDebounceTimer.Stop()
	}
	s.c2cDebounceTimer = time.AfterFunc(debounce, func() {
		s.flushC2CDebounce(gen)
	})
	s.mu.Unlock()
}

func (s *Service) handleGroupInbound(msg channel.InboundMessage) {
	cleanText := cleanGroupText(msg)
	if cleanText == "" {
		cleanText = attachmentFallbackText(msg.Attachments)
	}
	if cleanText == "" {
		return
	}

	if msg.Channel == "console" {
		s.recordOwnerActivity()
		roomID := strings.TrimSpace(msg.GroupID)
		if roomID == "" {
			roomID = core.DefaultC2CRoomID
		}
		if strings.HasPrefix(cleanText, "/") {
			s.launchBG(func(ctx context.Context) {
				s.handleControl(ctx, roomID, true, msg, cleanText)
			})
			return
		}
		var mentioned []string
		if msg.AgentID != "" {
			mentioned = []string{msg.AgentID}
		}
		s.dispatchUserTurn(roomID, true, cleanText, mentioned, msg.ReplyTo())
		return
	}

	// QQ 群内未绑定前允许通过多机器人同步发送的 /bindroom <alias> <code> 完成绑定。
	if s.tryHandleGroupBindRoom(msg, cleanText) {
		return
	}

	binding, err := s.deps.DB.GetRoomBinding(context.Background(), "qq", msg.BotID, msg.GroupID)
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			slog.Warn("lookup qq group room binding failed", "botId", msg.BotID, "groupId", msg.GroupID, "error", err)
		} else {
			slog.Warn(
				"ignored message from unbound qq group (use /bindroom <alias> in private chat first)",
				"botId", msg.BotID,
				"groupId", msg.GroupID,
			)
		}
		return
	}

	if !s.isAuthorizedGroupMember(msg.BotID, binding, msg.SenderID) {
		slog.Warn(
			"ignored qq group message from unauthorized member",
			"botId", msg.BotID,
			"roomId", binding.RoomID,
			"groupId", msg.GroupID,
		)
		return
	}

	roomID := binding.RoomID

	// 任何合法群入站消息（包括 @Bot /y 审批回复与普通对话）均第一时间采集新鲜被动 msg_id 锚点。
	if s.deps.QQPool != nil {
		s.deps.QQPool.HarvestAnchor(roomID, msg.BotID, msg.GroupID, msg.MessageID, msg.ReceivedAt)
	}

	s.recordOwnerActivity()

	// 斜杠控制与显式 /y /n 审批走零延迟快路径（锚点已提前刷新）；多 @ 同条控制指令做短窗防重。
	if strings.HasPrefix(cleanText, "/") {
		if !s.claimGroupControl(roomID, cleanText) {
			return
		}
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, true, msg, cleanText)
		})
		return
	}

	// 跨机器人多 @ 400ms 合并去重：严格按 (roomID, "owner", cleanText) 归并 MentionedAgents，绝不叠加 C2C 防抖。
	dedupWindow := s.groupDedupWindow()
	if dedupWindow <= 0 {
		var mentioned []string
		if msg.AgentID != "" {
			mentioned = []string{msg.AgentID}
		}
		s.dispatchUserTurn(roomID, true, cleanText, mentioned, msg.ReplyTo())
		return
	}

	key := groupDedupKey{
		roomID: roomID,
		sender: "owner",
		text:   cleanText,
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	if existing, ok := s.groupDedup[key]; ok {
		if msg.AgentID != "" && !slices.Contains(existing.agents, msg.AgentID) {
			existing.agents = append(existing.agents, msg.AgentID)
		}
		s.mu.Unlock()
		return
	}

	var agents []string
	if msg.AgentID != "" {
		agents = []string{msg.AgentID}
	}
	batch := &groupDedupBatch{
		roomID:      roomID,
		text:        cleanText,
		agents:      agents,
		replyTarget: msg.ReplyTo(),
	}
	batch.timer = time.AfterFunc(dedupWindow, func() {
		s.flushGroupDedup(key, batch)
	})
	s.groupDedup[key] = batch
	s.mu.Unlock()
}

func (s *Service) flushC2CDebounce(expectedGen uint64) {
	s.mu.Lock()
	if s.closing || s.c2cDebounceGen != expectedGen || len(s.c2cDebounceBuf) == 0 {
		s.mu.Unlock()
		return
	}
	batch := s.c2cDebounceBuf
	s.c2cDebounceBuf = nil
	s.c2cDebounceTimer = nil
	s.mu.Unlock()

	lines := make([]string, len(batch))
	for i, item := range batch {
		lines[i] = item.Text
	}
	last := batch[len(batch)-1]
	s.dispatchUserTurn(core.DefaultC2CRoomID, false, strings.Join(lines, "\n"), nil, last.ReplyTo())
}

func (s *Service) flushGroupDedup(key groupDedupKey, target *groupDedupBatch) {
	s.mu.Lock()
	cur, ok := s.groupDedup[key]
	if s.closing || !ok || cur != target {
		s.mu.Unlock()
		return
	}
	delete(s.groupDedup, key)
	agents := slices.Clone(cur.agents)
	text := cur.text
	roomID := cur.roomID
	replyTarget := cur.replyTarget
	s.mu.Unlock()

	s.dispatchUserTurn(roomID, true, text, agents, replyTarget)
}

// discardRoomBuffers 原子清空目标房间的 C2C 防抖缓冲与群聊多 @ 去重缓冲，防止 /stop、/new、/cd 后旧消息复活。
func (s *Service) discardRoomBuffers(roomID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	discarded := false
	if roomID == core.DefaultC2CRoomID {
		if s.c2cDebounceTimer != nil {
			s.c2cDebounceTimer.Stop()
			s.c2cDebounceTimer = nil
		}
		if len(s.c2cDebounceBuf) > 0 {
			discarded = true
			s.c2cDebounceBuf = nil
		}
		s.c2cDebounceGen++
	}
	for key, batch := range s.groupDedup {
		if key.roomID != roomID {
			continue
		}
		if batch.timer != nil {
			batch.timer.Stop()
		}
		delete(s.groupDedup, key)
		discarded = true
	}
	return discarded
}

func (s *Service) initOwner(ctx context.Context) error {
	if s.deps.Channel.Name() == "console" {
		s.mu.Lock()
		s.ownerID = console.OwnerID
		s.mu.Unlock()
		return nil
	}

	if cfgOwner := s.configuredC2COwner(); cfgOwner != "" {
		s.mu.Lock()
		s.ownerID = cfgOwner
		s.mu.Unlock()
		return nil
	}

	saved, ok, err := s.deps.DB.GetState(ctx, stateKeyOwnerOpenID)
	if err != nil {
		return err
	}
	if ok && strings.TrimSpace(saved) != "" {
		s.mu.Lock()
		s.ownerID = strings.TrimSpace(saved)
		s.mu.Unlock()
		return nil
	}

	code, err := generateSixDigitCode()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.pairingCode = code
	s.mu.Unlock()
	return nil
}

func (s *Service) configuredC2COwner() string {
	snap := s.snapshot()
	if snap == nil {
		return ""
	}
	if s.deps.QQPool != nil {
		if bot, ok := snap.QQ.BotByID(s.deps.QQPool.PrimaryBotID()); ok && strings.TrimSpace(bot.OwnerOpenID) != "" {
			return strings.TrimSpace(bot.OwnerOpenID)
		}
	}
	for _, bot := range snap.QQ.EnabledBots() {
		if owner := strings.TrimSpace(bot.OwnerOpenID); owner != "" {
			return owner
		}
	}
	return ""
}

func (s *Service) authorizeC2C(msg channel.InboundMessage, text string) bool {
	if msg.Channel == "console" {
		return true
	}

	// 优先校验接收机器人在配置中声明的专属 OwnerOpenID。
	if snap := s.snapshot(); snap != nil {
		if bot, ok := snap.QQ.BotByID(msg.BotID); ok && strings.TrimSpace(bot.OwnerOpenID) != "" {
			if msg.SenderID == strings.TrimSpace(bot.OwnerOpenID) {
				return true
			}
			slog.Warn("ignored c2c message from unauthorized sender", "botId", msg.BotID)
			return false
		}
	}

	s.mu.Lock()
	owner := s.ownerID
	code := s.pairingCode
	s.mu.Unlock()

	if owner != "" {
		if msg.SenderID != owner {
			slog.Warn("ignored c2c message from unauthorized sender", "botId", msg.BotID)
			return false
		}
		return true
	}

	fields := strings.Fields(text)
	if len(fields) == 2 && strings.EqualFold(fields[0], "/bind") && code != "" && fields[1] == code {
		if err := s.deps.DB.SetState(context.Background(), stateKeyOwnerOpenID, msg.SenderID); err != nil {
			slog.Error("persist c2c owner binding failed", "error", err)
			return false
		}
		s.mu.Lock()
		s.ownerID = msg.SenderID
		s.pairingCode = ""
		s.mu.Unlock()

		slog.Info("bound sole qq owner via pairing code", "botId", msg.BotID)
		s.launchBG(func(ctx context.Context) {
			sendCtx, cancel := context.WithTimeout(ctx, outboundTimeout)
			defer cancel()
			_ = s.sendReply(
				sendCtx,
				msg.ReplyTo(),
				"主人绑定成功，以后私聊只响应你本人。直接发消息即可对话，发送 /help 查看全部快捷控制。",
			)
		})
		return false
	}

	slog.Warn("ignored c2c message before owner binding", "botId", msg.BotID)
	return false
}

func (s *Service) isAuthorizedGroupMember(botID string, binding core.RoomBinding, memberID string) bool {
	if binding.OwnerMemberID != "" && memberID == binding.OwnerMemberID {
		return true
	}
	if snap := s.snapshot(); snap != nil {
		if bot, ok := snap.QQ.BotByID(botID); ok {
			if slices.Contains(bot.OwnerMemberOpenIDs, memberID) {
				return true
			}
		}
	}
	return false
}

func (s *Service) tryHandleGroupBindRoom(msg channel.InboundMessage, cleanText string) bool {
	fields := strings.Fields(cleanText)
	if len(fields) != 3 || !strings.EqualFold(fields[0], "/bindroom") {
		return false
	}
	alias := strings.TrimSpace(fields[1])
	code := strings.TrimSpace(fields[2])
	if alias == "" || code == "" {
		return false
	}

	now := time.Now()
	s.mu.Lock()
	ticket, ok := s.roomBindCodes[alias]
	valid := ok && ticket.code == code && now.Before(ticket.expiresAt)
	if ok && !now.Before(ticket.expiresAt) {
		delete(s.roomBindCodes, alias)
	}
	s.mu.Unlock()

	if !valid {
		slog.Warn(
			"rejected invalid or expired group bindroom code",
			"botId", msg.BotID,
			"groupId", msg.GroupID,
			"alias", alias,
		)
		return true
	}

	binding := core.RoomBinding{
		ChannelType:    "qq",
		BotID:          msg.BotID,
		ExternalChatID: msg.GroupID,
		RoomID:         ticket.roomID,
		OwnerMemberID:  msg.SenderID,
		BoundAt:        now.UTC(),
	}
	if err := s.deps.DB.UpsertRoomBinding(context.Background(), binding); err != nil {
		slog.Error(
			"upsert qq group room binding failed",
			"botId", msg.BotID,
			"roomId", ticket.roomID,
			"error", err,
		)
		return true
	}

	if s.deps.QQPool != nil {
		s.deps.QQPool.BindRoom(ticket.roomID, msg.BotID, msg.GroupID)
		s.deps.QQPool.HarvestAnchor(ticket.roomID, msg.BotID, msg.GroupID, msg.MessageID, msg.ReceivedAt)
	}

	agentLabel := msg.AgentID
	if snap := s.snapshot(); snap != nil {
		if def, found := snap.Agents.Get(msg.AgentID); found && def.Name != "" {
			agentLabel = fmt.Sprintf("%s (@%s)", def.Name, def.ID)
		}
	}

	slog.Info(
		"bound qq bot to group room",
		"botId", msg.BotID,
		"agentId", msg.AgentID,
		"roomId", ticket.roomID,
		"alias", alias,
		"groupId", msg.GroupID,
	)
	s.launchBG(func(ctx context.Context) {
		sendCtx, cancel := context.WithTimeout(ctx, outboundTimeout)
		defer cancel()
		reply := fmt.Sprintf(
			"机器人 %s（%s）已绑定至群聊房间「%s」，后续仅响应你本人的 @ 消息。",
			msg.BotID,
			agentLabel,
			alias,
		)
		_ = s.sendReply(sendCtx, msg.ReplyTo(), reply)
	})
	return true
}

func (s *Service) issueRoomBindTicket(room core.RoomMeta) (roomBindTicket, error) {
	code, err := generateSixDigitCode()
	if err != nil {
		return roomBindTicket{}, err
	}
	now := time.Now()
	ticket := roomBindTicket{
		roomID:    room.ID,
		alias:     room.Alias,
		code:      code,
		expiresAt: now.Add(roomBindCodeTTL),
	}

	s.mu.Lock()
	for alias, existing := range s.roomBindCodes {
		if !now.Before(existing.expiresAt) {
			delete(s.roomBindCodes, alias)
		}
	}
	s.roomBindCodes[room.Alias] = ticket
	s.mu.Unlock()
	return ticket, nil
}

func (s *Service) claimGroupControl(roomID, cleanText string) bool {
	key := roomID + "\x00" + cleanText
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, ts := range s.recentControls {
		if now.Sub(ts) > controlDedupTTL {
			delete(s.recentControls, k)
		}
	}
	if prev, ok := s.recentControls[key]; ok && now.Sub(prev) <= controlDedupTTL {
		return false
	}
	s.recentControls[key] = now
	return true
}

func (s *Service) recordOwnerActivity() {
	if s.deps.Proactive == nil {
		return
	}
	_ = s.deps.Proactive.RecordUserChat(context.Background(), time.Now().UTC())
}

func (s *Service) c2cDebounceDuration(msg channel.InboundMessage) time.Duration {
	if msg.Interactive || msg.Channel == "console" {
		return 0
	}
	if snap := s.snapshot(); snap != nil {
		if bot, ok := s.lookupQQBot(snap, msg.BotID); ok {
			if bot.DebounceMS <= 0 {
				return 0
			}
			return time.Duration(bot.DebounceMS) * time.Millisecond
		}
	}
	return defaultDebounce
}

func (s *Service) groupDedupWindow() time.Duration {
	if s.deps.QQPool != nil {
		return s.deps.QQPool.GroupDedupWindow()
	}
	if snap := s.snapshot(); snap != nil && snap.QQ.GroupDedupWindowMS > 0 {
		return time.Duration(snap.QQ.GroupDedupWindowMS) * time.Millisecond
	}
	return defaultDedupMS
}

func cleanGroupText(msg channel.InboundMessage) string {
	if msg.Channel == "qq" && msg.RawText != "" {
		if stripped := qq.StripAllMentions(msg.RawText); stripped != "" {
			return stripped
		}
	}
	return strings.TrimSpace(msg.Text)
}

func attachmentFallbackText(items []channel.Attachment) string {
	if len(items) == 0 {
		return ""
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		label := item.FileName
		if label == "" {
			label = item.Kind
		}
		if item.URL != "" {
			names = append(names, fmt.Sprintf("%s (%s)", label, item.URL))
		} else if label != "" {
			names = append(names, label)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "[收到附件] " + strings.Join(names, ", ")
}

func generateSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("generate pairing code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
