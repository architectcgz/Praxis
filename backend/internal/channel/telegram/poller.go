package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"praxis/internal/channel"
)

const (
	dedupCapacity = 512
	minRetryDelay = 1 * time.Second
	maxRetryDelay = 30 * time.Second
)

type getUpdatesRequest struct {
	Offset         int64    `json:"offset,omitempty"`
	Timeout        int      `json:"timeout"`
	AllowedUpdates []string `json:"allowed_updates"`
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
}

type tgDocument struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type tgSticker struct {
	FileID     string `json:"file_id"`
	IsAnimated bool   `json:"is_animated"`
	IsVideo    bool   `json:"is_video"`
}

type tgAnimation struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type tgAudio struct {
	FileName string `json:"file_name"`
	Title    string `json:"title"`
}

type tgPhotoSize struct {
	FileID string `json:"file_id"`
}

type tgVoice struct {
	FileID string `json:"file_id"`
}

type tgMessage struct {
	MessageID       int64         `json:"message_id"`
	Date            int64         `json:"date"`
	From            *tgUser       `json:"from"`
	Chat            tgChat        `json:"chat"`
	Text            string        `json:"text"`
	Caption         string        `json:"caption"`
	Entities        []tgEntity    `json:"entities"`
	CaptionEntities []tgEntity    `json:"caption_entities"`
	ReplyToMessage  *tgMessage    `json:"reply_to_message"`
	Photo           []tgPhotoSize `json:"photo"`
	Sticker         *tgSticker    `json:"sticker"`
	Animation       *tgAnimation  `json:"animation"`
	Document        *tgDocument   `json:"document"`
	Voice           *tgVoice      `json:"voice"`
	Audio           *tgAudio      `json:"audio"`
}

// Run 先调用 getMe 获取机器人身份，再以长轮询持续消费 message 更新并投递给上层路由，直至 ctx 取消。
func (c *Channel) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
	self, err := c.loadIdentity(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	c.setIdentity(self)
	slog.Info("telegram bot connected", "botId", self.id, "username", self.username)

	dedup := newMsgDedup(dedupCapacity)
	var offset int64
	backoff := minRetryDelay

	for {
		if ctx.Err() != nil {
			return nil
		}
		updates, pollErr := c.fetchUpdates(ctx, offset)
		if pollErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			delay := backoff
			if apiErr, ok := errors.AsType[*apiError](pollErr); ok && apiErr.isRateLimited() && apiErr.retryAfter > 0 {
				delay = apiErr.retryAfter
			} else {
				backoff = min(backoff*2, maxRetryDelay)
			}
			slog.Warn("telegram getUpdates failed; scheduling retry", "delay", delay, "error", pollErr)
			if sleepErr := sleepWithContext(ctx, delay); sleepErr != nil {
				return nil
			}
			continue
		}

		backoff = minRetryDelay
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			if upd.Message == nil {
				continue
			}
			c.handleMessage(upd.Message, self, dedup, onMessage)
		}
	}
}

func (c *Channel) loadIdentity(ctx context.Context) (botIdentity, error) {
	backoff := minRetryDelay
	for {
		if ctx.Err() != nil {
			return botIdentity{}, ctx.Err()
		}
		raw, err := c.callAPI(ctx, "getMe", requestTimeout, nil)
		if err == nil {
			var me tgUser
			if decodeErr := json.Unmarshal(raw, &me); decodeErr != nil || me.ID == 0 {
				return botIdentity{}, fmt.Errorf("decode telegram getMe result: %w", decodeErr)
			}
			return botIdentity{
				id:       me.ID,
				username: strings.ToLower(strings.TrimSpace(me.Username)),
			}, nil
		}
		if ctx.Err() != nil {
			return botIdentity{}, ctx.Err()
		}
		delay := backoff
		if apiErr, ok := errors.AsType[*apiError](err); ok && apiErr.isRateLimited() && apiErr.retryAfter > 0 {
			delay = apiErr.retryAfter
		} else {
			backoff = min(backoff*2, maxRetryDelay)
		}
		slog.Warn("telegram getMe failed; retrying", "delay", delay, "error", err)
		if sleepErr := sleepWithContext(ctx, delay); sleepErr != nil {
			return botIdentity{}, sleepErr
		}
	}
}

func (c *Channel) fetchUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	raw, err := c.callAPI(ctx, "getUpdates", pollHTTPTimeout, getUpdatesRequest{
		Offset:         offset,
		Timeout:        pollTimeoutSeconds,
		AllowedUpdates: []string{"message"},
	})
	if err != nil {
		return nil, err
	}
	var updates []tgUpdate
	if err := json.Unmarshal(raw, &updates); err != nil {
		return nil, fmt.Errorf("decode telegram getUpdates result: %w", err)
	}
	return updates, nil
}

func (c *Channel) handleMessage(
	msg *tgMessage,
	self botIdentity,
	dedup *msgDedup,
	onMessage func(channel.InboundMessage),
) {
	if msg.From == nil || msg.From.ID == 0 || msg.From.ID == self.id {
		return
	}
	var isGroup bool
	switch msg.Chat.Type {
	case "private":
		isGroup = false
	case "group", "supergroup":
		isGroup = true
	default:
		return
	}

	msgKey := fmt.Sprintf("%d:%d", msg.Chat.ID, msg.MessageID)
	if !dedup.mark(msgKey) {
		return
	}

	rawText := msg.Text
	entities := msg.Entities
	if rawText == "" && msg.Caption != "" {
		rawText = msg.Caption
		entities = msg.CaptionEntities
	}
	attachments := extractAttachments(msg)
	if strings.TrimSpace(rawText) == "" && len(attachments) == 0 {
		return
	}

	replyToSelf := msg.ReplyToMessage != nil &&
		msg.ReplyToMessage.From != nil &&
		msg.ReplyToMessage.From.ID == self.id

	text, addressed := parseInboundText(rawText, entities, self, isGroup, replyToSelf)
	if text == "" && len(attachments) == 0 {
		return
	}

	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	senderID := strconv.FormatInt(msg.From.ID, 10)
	groupID := ""
	if isGroup {
		groupID = chatID
	}
	receivedAt := time.Now().UTC()
	if msg.Date > 0 {
		receivedAt = time.Unix(msg.Date, 0).UTC()
	}

	slog.Info(
		"telegram inbound message",
		"group", isGroup,
		"addressed", addressed,
		"senderIsBot", msg.From.IsBot,
		"msgId", msgKey,
		"chars", utf8.RuneCountInString(text),
		"attachments", len(attachments),
	)
	onMessage(channel.InboundMessage{
		Channel:       c.Name(),
		MessageID:     msgKey,
		SenderID:      senderID,
		SenderName:    formatSenderName(msg.From),
		SenderIsBot:   msg.From.IsBot,
		ReplyTarget:   chatID,
		GroupID:       groupID,
		Text:          text,
		Attachments:   attachments,
		ReceivedAt:    receivedAt,
		ReplyAnchor:   strconv.FormatInt(msg.MessageID, 10),
		IsGroup:       isGroup,
		AddressedToMe: addressed,
	})
}

type byteSpan struct {
	start int
	end   int
}

// parseInboundText 基于 Telegram UTF-16 实体判断是否指向本机器人，并在命中时剥离本机 @username 后缀与提及。
func parseInboundText(
	rawText string,
	entities []tgEntity,
	self botIdentity,
	isGroup bool,
	replyToSelf bool,
) (string, bool) {
	if rawText == "" {
		return "", !isGroup || replyToSelf
	}
	var (
		removals          []byteSpan
		addressedByEntity bool
		targetedOtherBot  bool
	)
	for _, entity := range entities {
		start, end, ok := utf16SpanToByteRange(rawText, entity.Offset, entity.Length)
		if !ok {
			continue
		}
		token := rawText[start:end]
		switch entity.Type {
		case "mention":
			if self.username != "" && strings.EqualFold(token, "@"+self.username) {
				addressedByEntity = true
				removals = append(removals, byteSpan{start: start, end: end})
			}
		case "bot_command":
			head, targetBot, hasTarget := strings.Cut(token, "@")
			if !hasTarget {
				continue
			}
			if self.username != "" && strings.EqualFold(targetBot, self.username) {
				addressedByEntity = true
				removals = append(removals, byteSpan{
					start: start + len(head),
					end:   end,
				})
			} else if entity.Offset == 0 {
				targetedOtherBot = true
			}
		}
	}

	addressed := !isGroup || (!targetedOtherBot && (addressedByEntity || replyToSelf))
	if addressed && len(removals) > 0 {
		return removeByteSpans(rawText, removals), true
	}
	return strings.TrimSpace(rawText), addressed
}

// utf16SpanToByteRange 将 Telegram 协议使用的 UTF-16 偏移与长度转换为 UTF-8 字节区间 [start, end)。
func utf16SpanToByteRange(s string, offset, length int) (int, int, bool) {
	if offset < 0 || length <= 0 {
		return 0, 0, false
	}
	targetEnd := offset + length
	utf16Pos := 0
	startByte := -1
	for bytePos := 0; bytePos < len(s); {
		if utf16Pos == offset {
			startByte = bytePos
		}
		r, size := utf8.DecodeRuneInString(s[bytePos:])
		units := 1
		if r > 0xFFFF {
			units = 2
		}
		utf16Pos += units
		nextByte := bytePos + size
		if utf16Pos == targetEnd && startByte >= 0 {
			return startByte, nextByte, true
		}
		if utf16Pos > targetEnd {
			return 0, 0, false
		}
		bytePos = nextByte
	}
	return 0, 0, false
}

func removeByteSpans(raw string, spans []byteSpan) string {
	slices.SortFunc(spans, func(a, b byteSpan) int {
		return a.start - b.start
	})
	var b strings.Builder
	b.Grow(len(raw))
	cursor := 0
	skipped := false
	for _, sp := range spans {
		if sp.start < cursor || sp.end > len(raw) {
			continue
		}
		seg := raw[cursor:sp.start]
		if skipped {
			seg = trimAdjacentHorizontalSpace(b.String(), seg)
			skipped = false
		}
		b.WriteString(seg)
		cursor = sp.end
		skipped = true
	}
	tail := raw[cursor:]
	if skipped {
		tail = trimAdjacentHorizontalSpace(b.String(), tail)
	}
	b.WriteString(tail)
	return strings.TrimSpace(b.String())
}

func trimAdjacentHorizontalSpace(written, next string) string {
	if written == "" || strings.HasSuffix(written, "\n") ||
		strings.HasSuffix(written, " ") || strings.HasSuffix(written, "\t") {
		return strings.TrimLeft(next, " \t")
	}
	return next
}

func extractAttachments(msg *tgMessage) []channel.Attachment {
	var out []channel.Attachment
	if len(msg.Photo) > 0 {
		fileID := strings.TrimSpace(msg.Photo[len(msg.Photo)-1].FileID)
		att := channel.Attachment{Kind: "image"}
		if fileID != "" {
			att.URL = "tgfile:" + fileID
		}
		out = append(out, att)
	}
	if msg.Sticker != nil && !msg.Sticker.IsAnimated && !msg.Sticker.IsVideo {
		if fileID := strings.TrimSpace(msg.Sticker.FileID); fileID != "" {
			out = append(out, channel.Attachment{
				Kind:     "image",
				URL:      "tgfile:" + fileID,
				FileName: "sticker.webp",
			})
		}
	}
	if msg.Animation != nil {
		if fileID := strings.TrimSpace(msg.Animation.FileID); fileID != "" {
			name := strings.TrimSpace(msg.Animation.FileName)
			if name == "" {
				name = "animation.gif"
			}
			out = append(out, channel.Attachment{
				Kind:     "image",
				URL:      "tgfile:" + fileID,
				FileName: name,
			})
		}
	}
	if msg.Document != nil {
		kind := attachmentKind(msg.Document.MimeType)
		att := channel.Attachment{
			Kind:     kind,
			FileName: strings.TrimSpace(msg.Document.FileName),
		}
		if kind == "image" {
			if fileID := strings.TrimSpace(msg.Document.FileID); fileID != "" {
				att.URL = "tgfile:" + fileID
			}
		}
		out = append(out, att)
	}
	if msg.Voice != nil {
		out = append(out, channel.Attachment{Kind: "audio"})
	}
	if msg.Audio != nil {
		name := strings.TrimSpace(msg.Audio.FileName)
		if name == "" {
			name = strings.TrimSpace(msg.Audio.Title)
		}
		out = append(out, channel.Attachment{
			Kind:     "audio",
			FileName: name,
		})
	}
	return out
}

func attachmentKind(mimeType string) string {
	lower := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.HasPrefix(lower, "image/"):
		return "image"
	case strings.HasPrefix(lower, "audio/"):
		return "audio"
	case strings.HasPrefix(lower, "video/"):
		return "video"
	default:
		return "file"
	}
}

func formatSenderName(u *tgUser) string {
	full := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	username := strings.TrimSpace(u.Username)
	switch {
	case full != "" && username != "":
		return fmt.Sprintf("%s (@%s)", full, username)
	case full != "":
		return full
	case username != "":
		return "@" + username
	default:
		return strconv.FormatInt(u.ID, 10)
	}
}

type msgDedup struct {
	cap   int
	set   map[string]struct{}
	order []string
}

func newMsgDedup(capacity int) *msgDedup {
	return &msgDedup{
		cap: capacity,
		set: make(map[string]struct{}, capacity),
	}
}

func (d *msgDedup) mark(id string) bool {
	if _, exists := d.set[id]; exists {
		return false
	}
	if len(d.order) >= d.cap {
		oldest := d.order[0]
		d.order = d.order[1:]
		delete(d.set, oldest)
	}
	d.set[id] = struct{}{}
	d.order = append(d.order, id)
	return true
}
