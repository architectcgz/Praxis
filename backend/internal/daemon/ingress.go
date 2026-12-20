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
	"unicode"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/channel/console"
	"praxis/internal/engine"
	"praxis/internal/platform"
)

// HandleInbound 是全渠道统一入站入口：执行主人认证/群绑定 -> 安全闸门 -> 斜杠快路径 -> 旁观同步或引擎投递。
func (s *Service) HandleInbound(msg channel.InboundMessage) {
	if msg.IsGroup {
		s.handleGroupInbound(msg)
		return
	}
	s.handleC2CInbound(msg)
}

func (s *Service) handleC2CInbound(msg channel.InboundMessage) {
	text := mergeInboundText(msg.Text, msg.Attachments)
	if text == "" {
		return
	}
	msg.Text = text

	if !s.authorizeC2C(msg) {
		return
	}

	s.recordOwnerActivity()

	roomID := core.DefaultC2CRoomID
	if strings.HasPrefix(text, "/") {
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, msg.ReplyTo(), text)
		})
		return
	}

	debounce := s.c2cDebounceDuration(msg)
	if debounce <= 0 {
		s.dispatchTurn(roomID, "主人", text, "", msg.ReplyTo())
		return
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	st, ok := s.c2cDebounce[msg.Channel]
	if !ok {
		st = &c2cDebounceState{}
		s.c2cDebounce[msg.Channel] = st
	}
	st.buf = append(st.buf, msg)
	st.gen++
	gen := st.gen
	chName := msg.Channel
	if st.timer != nil {
		st.timer.Stop()
	}
	st.timer = time.AfterFunc(debounce, func() {
		s.flushC2CDebounce(chName, gen)
	})
	s.mu.Unlock()
}

func (s *Service) handleGroupInbound(msg channel.InboundMessage) {
	cleanText := mergeInboundText(msg.Text, msg.Attachments)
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
				s.handleControl(ctx, roomID, msg.ReplyTo(), cleanText)
			})
			return
		}
		s.dispatchTurn(roomID, "主人", cleanText, "", msg.ReplyTo())
		return
	}

	// 硬安全不变量：同伴机器人永远不能触发 /bindgroup、/stop、/y /n 或任何斜杠控制。
	if !msg.SenderIsBot && s.tryHandleGroupBind(msg, cleanText) {
		return
	}

	binding, ok := s.resolveGroupBinding(msg)
	if !ok {
		return
	}
	roomID := binding.RoomID
	addressed := s.isAddressedInGroup(msg, cleanText)

	if msg.SenderIsBot {
		s.handlePeerBotGroupMessage(msg, roomID, cleanText, addressed)
		return
	}
	s.handleHumanGroupMessage(msg, binding, cleanText, addressed)
}

func (s *Service) handleHumanGroupMessage(
	msg channel.InboundMessage,
	binding core.RoomBinding,
	cleanText string,
	addressed bool,
) {
	roomID := binding.RoomID
	isOwner := s.isGroupOwner(msg, binding)
	if isOwner {
		s.recordOwnerActivity()
		if s.tryHandleGroupControl(msg, roomID, cleanText, addressed) {
			if !isStatusControl(cleanText) {
				s.resetGroupBotHops(roomID)
			}
			return
		}
	}

	s.resetGroupBotHops(roomID)
	speaker := humanGroupSpeaker(msg, isOwner)
	// 非主人的斜杠指令或明确指向其他机器人的 /cmd@otherbot 仅做旁观同步，不触发本机控制或回复。
	if strings.HasPrefix(cleanText, "/") && (!isOwner || isTargetedToOtherBot(cleanText) || !addressed) {
		s.dispatchObserve(roomID, engine.ObservedMessage{
			Speaker: speaker,
			Text:    cleanText,
			At:      msg.ReceivedAt,
		})
		return
	}

	if !addressed {
		s.dispatchObserve(roomID, engine.ObservedMessage{
			Speaker: speaker,
			Text:    cleanText,
			At:      msg.ReceivedAt,
		})
		return
	}
	s.dispatchTurn(roomID, speaker, cleanText, "", msg.ReplyTo())
}

func (s *Service) handlePeerBotGroupMessage(
	msg channel.InboundMessage,
	roomID string,
	cleanText string,
	addressed bool,
) {
	s.mu.Lock()
	s.groupBotHops[roomID]++
	hops := s.groupBotHops[roomID]
	s.mu.Unlock()

	maxHops := s.groupMaxBotHops()
	speaker := peerBotSpeaker(msg)

	if !addressed || hops > maxHops {
		if addressed && hops > maxHops {
			slog.Info(
				"bot hop limit exceeded; recording peer bot message as passive observation",
				"roomId", roomID,
				"hops", hops,
				"maxHops", maxHops,
				"speaker", speaker,
			)
		}
		s.dispatchObserve(roomID, engine.ObservedMessage{
			Speaker: speaker,
			Text:    cleanText,
			At:      msg.ReceivedAt,
		})
		return
	}

	extraHint := ""
	if hops == maxHops {
		extraHint = groupMaxHopsHint
	}
	s.dispatchTurn(roomID, speaker, cleanText, extraHint, msg.ReplyTo())
}

func (s *Service) tryHandleGroupControl(
	msg channel.InboundMessage,
	roomID string,
	cleanText string,
	addressed bool,
) bool {
	if !strings.HasPrefix(cleanText, "/") || isTargetedToOtherBot(cleanText) {
		return false
	}
	fields := strings.Fields(cleanText)
	if len(fields) == 0 {
		return false
	}
	verb := strings.ToLower(fields[0])

	switch verb {
	case "/y", "/approve", "/n", "/deny":
		if !addressed && s.deps.Engine.RoomStatus(roomID).Pending == nil {
			return true
		}
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, msg.ReplyTo(), cleanText)
		})
		return true

	case "/stop":
		if !addressed && s.deps.Engine.RoomStatus(roomID).Kind == core.RoomIdle {
			return true
		}
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, msg.ReplyTo(), cleanText)
		})
		return true

	case "/help", "/new", "/cd", "/model", "/mode", "/compact",
		"/schedules", "/mcp", "/skills", "/memory", "/humanlike", "/reload", "/status":
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, msg.ReplyTo(), cleanText)
		})
		return true

	default:
		if !addressed {
			return false
		}
		s.launchBG(func(ctx context.Context) {
			s.handleControl(ctx, roomID, msg.ReplyTo(), cleanText)
		})
		return true
	}
}

func (s *Service) resolveGroupBinding(msg channel.InboundMessage) (core.RoomBinding, bool) {
	ctx := context.Background()
	binding, err := s.deps.DB.GetRoomBinding(ctx, msg.Channel, msg.GroupID)
	if err == nil {
		return binding, true
	}
	if !errors.Is(err, core.ErrNotFound) {
		slog.Warn(
			"lookup group room binding failed",
			"channel", msg.Channel,
			"groupId", msg.GroupID,
			"error", err,
		)
		return core.RoomBinding{}, false
	}

	if msg.Channel == "telegram" && s.isAllowedTelegramGroup(msg.GroupID) {
		created, autoErr := s.autoBindTelegramGroup(ctx, msg.GroupID)
		if autoErr != nil {
			slog.Warn(
				"auto-bind allowed telegram group failed",
				"groupId", msg.GroupID,
				"error", autoErr,
			)
			return core.RoomBinding{}, false
		}
		return created, true
	}

	slog.Debug(
		"ignored message from unbound group",
		"channel", msg.Channel,
		"groupId", msg.GroupID,
	)
	return core.RoomBinding{}, false
}

func (s *Service) tryHandleGroupBind(msg channel.InboundMessage, cleanText string) bool {
	if !strings.HasPrefix(cleanText, "/") || isTargetedToOtherBot(cleanText) {
		return false
	}
	fields := strings.Fields(cleanText)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/bindgroup") {
		return false
	}

	switch msg.Channel {
	case "telegram":
		return s.handleTelegramGroupBind(msg, fields[1:])
	case "qq":
		return s.handleQQGroupBind(msg, fields[1:])
	default:
		return false
	}
}

func (s *Service) handleTelegramGroupBind(msg channel.InboundMessage, args []string) bool {
	if !s.isChannelOwner("telegram", msg.SenderID) {
		slog.Warn(
			"rejected /bindgroup from non-owner in telegram group",
			"groupId", msg.GroupID,
		)
		return true
	}

	ctx := context.Background()
	alias := ""
	if len(args) > 0 {
		alias = strings.TrimSpace(args[0])
		if !platform.ValidResourceName(alias) {
			s.replyAsync(msg.ReplyTo(), "群聊房间别名仅支持字母、数字、连字符和下划线（不超过 128 字符）。")
			return true
		}
	}

	existing, err := s.deps.DB.GetRoomBinding(ctx, "telegram", msg.GroupID)
	if err == nil && alias == "" {
		meta, metaErr := s.roomMeta(ctx, existing.RoomID)
		label := existing.RoomID
		if metaErr == nil && meta.Alias != "" {
			label = fmt.Sprintf("「%s」（%s）", meta.Alias, meta.ID)
		}
		s.replyAsync(msg.ReplyTo(), fmt.Sprintf("当前 Telegram 群已绑定至房间 %s。", label))
		return true
	}

	room, roomErr := s.findOrCreateGroupRoom(ctx, alias, defaultGroupAlias("tg", msg.GroupID))
	if roomErr != nil {
		s.replyAsync(msg.ReplyTo(), core.UserMessageOf(roomErr))
		return true
	}

	binding := core.RoomBinding{
		ChannelType:    "telegram",
		ExternalChatID: msg.GroupID,
		RoomID:         room.ID,
		OwnerMemberID:  msg.SenderID,
		BoundAt:        time.Now().UTC(),
	}
	if err := s.deps.DB.UpsertRoomBinding(ctx, binding); err != nil {
		slog.Error("upsert telegram group binding failed", "groupId", msg.GroupID, "error", err)
		s.replyAsync(msg.ReplyTo(), "保存 Telegram 群绑定失败，请稍后重试。")
		return true
	}

	slog.Info(
		"bound telegram group room",
		"roomId", room.ID,
		"alias", room.Alias,
		"groupId", msg.GroupID,
	)
	label := room.ID
	if room.Alias != "" {
		label = fmt.Sprintf("「%s」（%s）", room.Alias, room.ID)
	}
	s.replyAsync(msg.ReplyTo(), fmt.Sprintf("当前 Telegram 群已绑定至房间 %s。", label))
	return true
}

func (s *Service) handleQQGroupBind(msg channel.InboundMessage, args []string) bool {
	ctx := context.Background()
	now := time.Now()

	// 方式 1：使用私聊生成的 10 分钟绑定码 /bindgroup <别名> <绑定码>。
	if len(args) >= 2 {
		alias := strings.TrimSpace(args[0])
		code := strings.TrimSpace(args[1])
		if alias == "" || code == "" {
			return true
		}
		ticket, valid := s.verifyRoomBindTicket(alias, code, now)
		if !valid {
			slog.Warn("rejected invalid or expired qq group bind code", "groupId", msg.GroupID, "alias", alias)
			return true
		}
		binding := core.RoomBinding{
			ChannelType:    "qq",
			ExternalChatID: msg.GroupID,
			RoomID:         ticket.roomID,
			OwnerMemberID:  msg.SenderID,
			BoundAt:        now.UTC(),
		}
		if err := s.deps.DB.UpsertRoomBinding(ctx, binding); err != nil {
			slog.Error("upsert qq group binding failed", "groupId", msg.GroupID, "error", err)
			return true
		}
		slog.Info("bound qq group room via ticket", "roomId", ticket.roomID, "alias", alias, "groupId", msg.GroupID)
		s.replyAsync(
			msg.ReplyTo(),
			fmt.Sprintf("当前 QQ 群已绑定至房间「%s」（%s），后续将响应群内 @ 消息。", alias, ticket.roomID),
		)
		return true
	}

	// 方式 2：若发送者已是 QQ 授权主人，支持一步直接 /bindgroup [别名]。
	if !s.isChannelOwner("qq", msg.SenderID) {
		slog.Warn("rejected unauthorized qq /bindgroup without ticket", "groupId", msg.GroupID)
		return true
	}

	alias := ""
	if len(args) == 1 {
		alias = strings.TrimSpace(args[0])
		if !platform.ValidResourceName(alias) {
			s.replyAsync(msg.ReplyTo(), "群聊房间别名仅支持字母、数字、连字符和下划线（不超过 128 字符）。")
			return true
		}
	}
	room, err := s.findOrCreateGroupRoom(ctx, alias, defaultGroupAlias("qq", msg.GroupID))
	if err != nil {
		s.replyAsync(msg.ReplyTo(), core.UserMessageOf(err))
		return true
	}
	binding := core.RoomBinding{
		ChannelType:    "qq",
		ExternalChatID: msg.GroupID,
		RoomID:         room.ID,
		OwnerMemberID:  msg.SenderID,
		BoundAt:        now.UTC(),
	}
	if err := s.deps.DB.UpsertRoomBinding(ctx, binding); err != nil {
		slog.Error("upsert qq group direct binding failed", "groupId", msg.GroupID, "error", err)
		return true
	}
	slog.Info("bound qq group room directly", "roomId", room.ID, "alias", room.Alias, "groupId", msg.GroupID)
	label := room.ID
	if room.Alias != "" {
		label = fmt.Sprintf("「%s」（%s）", room.Alias, room.ID)
	}
	s.replyAsync(msg.ReplyTo(), fmt.Sprintf("当前 QQ 群已绑定至房间 %s。", label))
	return true
}

func (s *Service) autoBindTelegramGroup(ctx context.Context, groupID string) (core.RoomBinding, error) {
	room, err := s.findOrCreateGroupRoom(ctx, "", defaultGroupAlias("tg", groupID))
	if err != nil {
		return core.RoomBinding{}, err
	}
	binding := core.RoomBinding{
		ChannelType:    "telegram",
		ExternalChatID: groupID,
		RoomID:         room.ID,
		OwnerMemberID:  s.channelOwner("telegram"),
		BoundAt:        time.Now().UTC(),
	}
	if err := s.deps.DB.UpsertRoomBinding(ctx, binding); err != nil {
		return core.RoomBinding{}, err
	}
	slog.Info("auto-bound allowed telegram group", "groupId", groupID, "roomId", room.ID, "alias", room.Alias)
	return binding, nil
}

func (s *Service) findOrCreateGroupRoom(
	ctx context.Context,
	explicitAlias string,
	fallbackAlias string,
) (core.RoomMeta, error) {
	if explicitAlias != "" {
		room, err := s.deps.DB.GetRoomByAlias(ctx, explicitAlias)
		if err == nil {
			if room.Kind != core.RoomGroup {
				return core.RoomMeta{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("别名 %q 已被非群聊房间占用，请换一个别名。", explicitAlias),
					fmt.Errorf("alias %q belongs to non-group room", explicitAlias),
				)
			}
			return room, nil
		}
		if !errors.Is(err, core.ErrNotFound) {
			return core.RoomMeta{}, err
		}
		return s.deps.Engine.CreateGroupRoom(ctx, explicitAlias)
	}

	if fallbackAlias != "" && platform.ValidResourceName(fallbackAlias) {
		if room, err := s.deps.Engine.CreateGroupRoom(ctx, fallbackAlias); err == nil {
			return room, nil
		}
	}
	return s.deps.Engine.CreateGroupRoom(ctx, "")
}

func (s *Service) flushC2CDebounce(channelName string, expectedGen uint64) {
	s.mu.Lock()
	st, ok := s.c2cDebounce[channelName]
	if s.closing || !ok || st.gen != expectedGen || len(st.buf) == 0 {
		s.mu.Unlock()
		return
	}
	batch := st.buf
	st.buf = nil
	st.timer = nil
	s.mu.Unlock()

	lines := make([]string, len(batch))
	for i, item := range batch {
		lines[i] = item.Text
	}
	last := batch[len(batch)-1]
	s.dispatchTurn(core.DefaultC2CRoomID, "主人", strings.Join(lines, "\n"), "", last.ReplyTo())
}

// discardRoomBuffers 原子清空目标房间的待发防抖缓冲，防止 /stop、/new、/cd 后旧消息复活。
func (s *Service) discardRoomBuffers(roomID string) bool {
	if roomID != core.DefaultC2CRoomID {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	discarded := false
	for _, st := range s.c2cDebounce {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		if len(st.buf) > 0 {
			discarded = true
			st.buf = nil
		}
		st.gen++
	}
	return discarded
}

func (s *Service) initOwners(ctx context.Context) error {
	if s.hasChannel("console") {
		s.mu.Lock()
		s.owners["console"] = console.OwnerID
		s.mu.Unlock()
	}

	if s.hasChannel("telegram") {
		if err := s.initChannelOwner(ctx, "telegram", stateKeyTGOwnerID, ""); err != nil {
			return err
		}
	}
	if s.hasChannel("qq") {
		if err := s.initChannelOwner(ctx, "qq", stateKeyQQOwnerOpenID, stateKeyLegacyQQOwnerID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) initChannelOwner(
	ctx context.Context,
	channelName string,
	stateKey string,
	fallbackKey string,
) error {
	if cfgOwner := s.configuredChannelOwner(channelName); cfgOwner != "" {
		s.mu.Lock()
		s.owners[channelName] = cfgOwner
		s.mu.Unlock()
		return nil
	}

	saved, ok, err := s.deps.DB.GetState(ctx, stateKey)
	if err != nil {
		return err
	}
	if (!ok || strings.TrimSpace(saved) == "") && fallbackKey != "" {
		saved, ok, err = s.deps.DB.GetState(ctx, fallbackKey)
		if err != nil {
			return err
		}
	}
	if ok && strings.TrimSpace(saved) != "" {
		s.mu.Lock()
		s.owners[channelName] = strings.TrimSpace(saved)
		s.mu.Unlock()
		return nil
	}

	code, err := generateSixDigitCode()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.pairingCodes[channelName] = code
	s.mu.Unlock()
	return nil
}

func (s *Service) configuredChannelOwner(channelName string) string {
	snap := s.snapshot()
	if snap == nil {
		return ""
	}
	switch channelName {
	case "telegram":
		return strings.TrimSpace(snap.Telegram.OwnerUserID)
	case "qq":
		return strings.TrimSpace(snap.QQ.OwnerOpenID)
	default:
		return ""
	}
}

func (s *Service) channelOwner(channelName string) string {
	if channelName == "console" {
		return console.OwnerID
	}
	if cfgOwner := s.configuredChannelOwner(channelName); cfgOwner != "" {
		return cfgOwner
	}
	s.mu.Lock()
	owner := s.owners[channelName]
	s.mu.Unlock()
	return owner
}

func (s *Service) pairingCodeFor(channelName string) string {
	s.mu.Lock()
	code := s.pairingCodes[channelName]
	s.mu.Unlock()
	return code
}

func (s *Service) isChannelOwner(channelName, senderID string) bool {
	if channelName == "console" {
		return true
	}
	owner := s.channelOwner(channelName)
	return owner != "" && senderID == owner
}

func (s *Service) isGroupOwner(msg channel.InboundMessage, binding core.RoomBinding) bool {
	if msg.SenderIsBot {
		return false
	}
	if msg.Channel == "console" {
		return true
	}
	if s.isChannelOwner(msg.Channel, msg.SenderID) {
		return true
	}
	return binding.OwnerMemberID != "" && msg.SenderID == binding.OwnerMemberID
}

func (s *Service) authorizeC2C(msg channel.InboundMessage) bool {
	if msg.Channel == "console" {
		return true
	}
	if msg.SenderIsBot {
		return false
	}

	if owner := s.channelOwner(msg.Channel); owner != "" {
		if msg.SenderID != owner {
			slog.Warn("ignored c2c message from unauthorized sender", "channel", msg.Channel)
			return false
		}
		return true
	}

	code := s.pairingCodeFor(msg.Channel)
	fields := strings.Fields(msg.Text)
	if len(fields) == 2 && strings.EqualFold(fields[0], "/bind") && code != "" && fields[1] == code {
		stateKey := stateKeyForChannel(msg.Channel)
		if stateKey == "" {
			return false
		}
		if err := s.deps.DB.SetState(context.Background(), stateKey, msg.SenderID); err != nil {
			slog.Error("persist c2c owner binding failed", "channel", msg.Channel, "error", err)
			return false
		}
		s.mu.Lock()
		s.owners[msg.Channel] = msg.SenderID
		delete(s.pairingCodes, msg.Channel)
		s.mu.Unlock()

		slog.Info("bound sole owner via pairing code", "channel", msg.Channel)
		s.replyAsync(
			msg.ReplyTo(),
			"主人绑定成功，以后私聊只响应你本人。直接发消息即可对话，发送 /help 查看全部快捷控制。",
		)
		return false
	}

	slog.Warn("ignored c2c message before owner binding", "channel", msg.Channel)
	return false
}

func (s *Service) isAllowedTelegramGroup(groupID string) bool {
	snap := s.snapshot()
	if snap == nil || groupID == "" {
		return false
	}
	return slices.Contains(snap.Telegram.AllowedGroupIDs, groupID)
}

func (s *Service) isAddressedInGroup(msg channel.InboundMessage, text string) bool {
	if msg.AddressedToMe {
		return true
	}
	if isTargetedToOtherBot(text) {
		return false
	}

	lowerText := strings.ToLower(text)
	if username := s.botUsername(msg.Channel); username != "" {
		if containsMentionToken(lowerText, "@"+strings.ToLower(username)) {
			return true
		}
	}

	snap := s.snapshot()
	if snap == nil {
		return false
	}
	primary := snap.Agents.Primary()
	if name := strings.TrimSpace(primary.Name); name != "" {
		if containsMentionToken(lowerText, strings.ToLower(name)) {
			return true
		}
	}
	for _, alias := range primary.Aliases {
		if trimmed := strings.TrimSpace(alias); trimmed != "" {
			if containsMentionToken(lowerText, strings.ToLower(trimmed)) {
				return true
			}
		}
	}
	return false
}

func (s *Service) issueRoomBindTicket(roomID, alias string) (roomBindTicket, error) {
	code, err := generateSixDigitCode()
	if err != nil {
		return roomBindTicket{}, err
	}
	now := time.Now()
	ticket := roomBindTicket{
		roomID:    roomID,
		code:      code,
		expiresAt: now.Add(roomBindCodeTTL),
	}

	s.mu.Lock()
	for k, existing := range s.roomBindCodes {
		if !now.Before(existing.expiresAt) {
			delete(s.roomBindCodes, k)
		}
	}
	s.roomBindCodes[alias] = ticket
	s.mu.Unlock()
	return ticket, nil
}

func (s *Service) verifyRoomBindTicket(alias, code string, now time.Time) (roomBindTicket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ticket, ok := s.roomBindCodes[alias]
	if !ok {
		return roomBindTicket{}, false
	}
	if !now.Before(ticket.expiresAt) {
		delete(s.roomBindCodes, alias)
		return roomBindTicket{}, false
	}
	if ticket.code != code {
		return roomBindTicket{}, false
	}
	return ticket, true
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
	snap := s.snapshot()
	switch msg.Channel {
	case "telegram":
		if snap != nil {
			if snap.Telegram.DebounceMS <= 0 {
				return 0
			}
			return time.Duration(snap.Telegram.DebounceMS) * time.Millisecond
		}
		return defaultTGDebounce
	case "qq":
		if snap != nil {
			if snap.QQ.DebounceMS <= 0 {
				return 0
			}
			return time.Duration(snap.QQ.DebounceMS) * time.Millisecond
		}
		return defaultQQDebounce
	default:
		return 0
	}
}

func (s *Service) replyAsync(target channel.OutboundTarget, text string) {
	s.launchBG(func(_ context.Context) {
		sendCtx, cancel := context.WithTimeout(context.Background(), outboundTimeout)
		defer cancel()
		_ = s.sendReply(sendCtx, target, text)
	})
}

func stateKeyForChannel(channelName string) string {
	switch channelName {
	case "telegram":
		return stateKeyTGOwnerID
	case "qq":
		return stateKeyQQOwnerOpenID
	default:
		return ""
	}
}

func humanGroupSpeaker(msg channel.InboundMessage, isOwner bool) string {
	if name := strings.TrimSpace(msg.SenderName); name != "" {
		return name
	}
	if isOwner {
		return "主人"
	}
	if id := strings.TrimSpace(msg.SenderID); id != "" {
		return id
	}
	return "群成员"
}

func peerBotSpeaker(msg channel.InboundMessage) string {
	if name := strings.TrimSpace(msg.SenderName); name != "" {
		return name
	}
	if id := strings.TrimSpace(msg.SenderID); id != "" {
		return id
	}
	return "协作机器人"
}

func defaultGroupAlias(prefix, groupID string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('-')
	for _, r := range groupID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	alias := b.String()
	if len(alias) <= len(prefix)+1 {
		return ""
	}
	if len(alias) > 64 {
		alias = alias[:64]
	}
	return alias
}

func (s *Service) resetGroupBotHops(roomID string) {
	s.mu.Lock()
	s.groupBotHops[roomID] = 0
	s.mu.Unlock()
}

func isStatusControl(text string) bool {
	fields := strings.Fields(text)
	return len(fields) > 0 && strings.EqualFold(fields[0], "/status")
}

// isTargetedToOtherBot 判断斜杠指令是否带有指向其他机器人的 @bot 后缀（由通道层在未命中本机时原样保留）。
func isTargetedToOtherBot(text string) bool {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	return strings.HasPrefix(fields[0], "/") && strings.Contains(fields[0], "@")
}

// containsMentionToken 按词边界检查小写文本中是否提及指定名称、别名或 @username，规避邮箱与子串误命中。
func containsMentionToken(lowerText, lowerToken string) bool {
	if lowerText == "" || lowerToken == "" {
		return false
	}
	firstRune, _ := utf8.DecodeRuneInString(lowerToken)
	lastRune, _ := utf8.DecodeLastRuneInString(lowerToken)
	checkLeftBoundary := firstRune <= utf8.RuneSelf
	checkRightBoundary := lastRune <= utf8.RuneSelf

	offset := 0
	for offset < len(lowerText) {
		idx := strings.Index(lowerText[offset:], lowerToken)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(lowerToken)

		leftOK := true
		if start > 0 && checkLeftBoundary {
			prev, prevSize := utf8.DecodeLastRuneInString(lowerText[:start])
			if isMentionWordRune(prev) {
				leftOK = false
			} else if prev == '@' && start-prevSize > 0 {
				beforeAt, _ := utf8.DecodeLastRuneInString(lowerText[:start-prevSize])
				if isMentionWordRune(beforeAt) {
					leftOK = false
				}
			}
		}

		rightOK := true
		if end < len(lowerText) && checkRightBoundary {
			next, _ := utf8.DecodeRuneInString(lowerText[end:])
			if isMentionWordRune(next) {
				rightOK = false
			}
		}

		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func isMentionWordRune(r rune) bool {
	if r == '_' || r == '-' {
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func mergeInboundText(rawText string, items []channel.Attachment) string {
	trimmed := strings.TrimSpace(rawText)
	att := attachmentFallbackText(items)
	if trimmed == "" {
		return att
	}
	if att == "" || strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	return trimmed + "\n" + att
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
