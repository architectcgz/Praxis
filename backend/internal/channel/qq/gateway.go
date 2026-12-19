package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"

	"praxis/internal/channel"
)

const (
	intentGroupAndC2C = 1 << 25

	opDispatch        = 0
	opHeartbeat       = 1
	opIdentify        = 2
	opResume          = 6
	opReconnect       = 7
	opInvalidSession  = 9
	opHello           = 10
	opHeartbeatACK    = 11
	dedupCapacity     = 512
	wsReadLimitBytes  = 2 << 20
	wsWriteTimeout    = 10 * time.Second
	minReconnectDelay = 1 * time.Second
	maxReconnectDelay = 30 * time.Second
)

type wsPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

type wsHello struct {
	HeartbeatInterval int `json:"heartbeat_interval"`
}

type wsReady struct {
	SessionID string `json:"session_id"`
}

type qqAttachment struct {
	ContentType string `json:"content_type"`
	Filename    string `json:"filename"`
	Height      int    `json:"height"`
	Width       int    `json:"width"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
}

type c2cMessageEvent struct {
	ID          string         `json:"id"`
	Content     string         `json:"content"`
	Timestamp   string         `json:"timestamp"`
	Attachments []qqAttachment `json:"attachments"`
	Author      struct {
		UserOpenID string `json:"user_openid"`
	} `json:"author"`
}

type groupAtMessageEvent struct {
	ID          string         `json:"id"`
	Content     string         `json:"content"`
	Timestamp   string         `json:"timestamp"`
	GroupOpenID string         `json:"group_openid"`
	Attachments []qqAttachment `json:"attachments"`
	Author      struct {
		MemberOpenID string `json:"member_openid"`
	} `json:"author"`
}

type gatewaySession struct {
	sessionID string
	lastSeq   atomic.Int64
	hasSeq    atomic.Bool
	dedup     *msgDedup
}

// Run 维持单个 QQ 官方机器人 WebSocket 长连接、心跳 ACK 看门狗、断线重连与事件分发，直至 ctx 取消。
func (c *Client) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
	state := &gatewaySession{
		dedup: newMsgDedup(dedupCapacity),
	}
	backoff := minReconnectDelay

	for {
		if ctx.Err() != nil {
			return nil
		}
		connectedAt := time.Now()
		err := c.runGatewayOnce(ctx, state, onMessage)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(connectedAt) > time.Minute {
			backoff = minReconnectDelay
		}
		slog.Warn(
			"qq gateway disconnected; scheduling reconnect",
			"botId", c.cfg.ID,
			"delay", backoff,
			"error", err,
		)

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = min(backoff*2, maxReconnectDelay)
	}
}

func (c *Client) runGatewayOnce(
	ctx context.Context,
	state *gatewaySession,
	onMessage func(channel.InboundMessage),
) error {
	wsURL, err := c.fetchGatewayURL(ctx)
	if err != nil {
		return err
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return err
	}

	slog.Info("qq gateway connecting", "botId", c.cfg.ID)
	dialCtx, cancelDial := context.WithTimeout(ctx, requestTimeout)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
	})
	cancelDial()
	if err != nil {
		return fmt.Errorf("dial qq gateway: %w", err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(wsReadLimitBytes)

	// 读取首帧 Hello 以获取服务端下发的心跳周期。
	first, err := readWSPayload(ctx, conn)
	if err != nil {
		return fmt.Errorf("read qq gateway hello: %w", err)
	}
	if first.Op != opHello {
		return fmt.Errorf("expected qq gateway hello (op=10), got op=%d", first.Op)
	}
	var hello wsHello
	if err := json.Unmarshal(first.D, &hello); err != nil || hello.HeartbeatInterval <= 0 {
		return fmt.Errorf("invalid qq gateway hello payload: %w", err)
	}

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	var writeMu sync.Mutex
	writeJSON := func(msg any) error {
		encoded, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		wCtx, cancel := context.WithTimeout(connCtx, wsWriteTimeout)
		defer cancel()
		return conn.Write(wCtx, websocket.MessageText, encoded)
	}

	sendHeartbeat := func() error {
		var seqVal any
		if state.hasSeq.Load() {
			seqVal = state.lastSeq.Load()
		}
		return writeJSON(map[string]any{
			"op": opHeartbeat,
			"d":  seqVal,
		})
	}

	attemptedResume := false
	if state.sessionID != "" && state.hasSeq.Load() {
		attemptedResume = true
		if err := writeJSON(map[string]any{
			"op": opResume,
			"d": map[string]any{
				"token":      "QQBot " + token,
				"session_id": state.sessionID,
				"seq":        state.lastSeq.Load(),
			},
		}); err != nil {
			state.sessionID = ""
			state.hasSeq.Store(false)
			return fmt.Errorf("send qq resume: %w", err)
		}
	} else {
		if err := writeJSON(map[string]any{
			"op": opIdentify,
			"d": map[string]any{
				"token":   "QQBot " + token,
				"intents": intentGroupAndC2C,
				"shard":   []int{0, 1},
				"properties": map[string]string{
					"os":      "praxis",
					"browser": "praxis",
					"device":  "praxis",
				},
			},
		}); err != nil {
			return fmt.Errorf("send qq identify: %w", err)
		}
	}

	var awaitingACK atomic.Bool
	hbErrCh := make(chan error, 1)
	reportHBErr := func(hbErr error) {
		select {
		case hbErrCh <- hbErr:
		default:
		}
		cancelConn()
	}

	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(time.Duration(hello.HeartbeatInterval) * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				if awaitingACK.Load() {
					slog.Warn("qq gateway heartbeat ack timeout; forcing reconnect", "botId", c.cfg.ID)
					reportHBErr(errors.New("qq gateway heartbeat ack timeout"))
					return
				}
				awaitingACK.Store(true)
				if err := sendHeartbeat(); err != nil {
					slog.Warn("qq gateway heartbeat send failed", "botId", c.cfg.ID, "error", err)
					reportHBErr(fmt.Errorf("send qq heartbeat: %w", err))
					return
				}
			}
		}
	}()
	defer func() {
		cancelConn()
		<-hbDone
	}()

	established := false
	for {
		frame, err := readWSPayload(connCtx, conn)
		if err != nil {
			if attemptedResume && !established {
				// Resume 尚未收到 READY/RESUMED 即断开，清空旧会话 ID 以便下次改走全新 Identify。
				state.sessionID = ""
				state.hasSeq.Store(false)
			}
			select {
			case hbErr := <-hbErrCh:
				return hbErr
			default:
				return err
			}
		}
		if frame.S != nil {
			state.lastSeq.Store(*frame.S)
			state.hasSeq.Store(true)
		}
		switch frame.Op {
		case opDispatch:
			if frame.T == "READY" || frame.T == "RESUMED" {
				established = true
			}
			c.handleDispatch(frame.T, frame.D, state, onMessage)
		case opHeartbeat:
			if err := sendHeartbeat(); err != nil {
				return fmt.Errorf("reply qq heartbeat: %w", err)
			}
		case opReconnect:
			return errors.New("qq gateway requested reconnect")
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(frame.D, &resumable)
			if !resumable {
				state.sessionID = ""
				state.hasSeq.Store(false)
			}
			return errors.New("qq gateway invalid session")
		case opHeartbeatACK:
			awaitingACK.Store(false)
		}
	}
}

func (c *Client) handleDispatch(
	eventType string,
	raw json.RawMessage,
	state *gatewaySession,
	onMessage func(channel.InboundMessage),
) {
	switch eventType {
	case "READY":
		var ready wsReady
		if json.Unmarshal(raw, &ready) == nil && ready.SessionID != "" {
			state.sessionID = ready.SessionID
			slog.Info("qq gateway connected and ready", "botId", c.cfg.ID)
		}
	case "RESUMED":
		slog.Info("qq gateway session resumed", "botId", c.cfg.ID)
	case "C2C_MESSAGE_CREATE":
		var ev c2cMessageEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			slog.Warn("decode qq c2c message failed", "botId", c.cfg.ID, "error", err)
			return
		}
		msgID := strings.TrimSpace(ev.ID)
		openID := strings.TrimSpace(ev.Author.UserOpenID)
		text := strings.TrimSpace(ev.Content)
		attachments := convertAttachments(ev.Attachments)
		if msgID == "" || openID == "" || (text == "" && len(attachments) == 0) {
			return
		}
		if !state.dedup.Mark(msgID) {
			return
		}
		now := time.Now()
		c.RecordInboundMsg(msgID, now)
		receivedAt := parseEventTimestamp(ev.Timestamp, now.UTC())
		slog.Info(
			"qq inbound c2c message",
			"botId", c.cfg.ID,
			"msgId", msgID,
			"chars", utf8.RuneCountInString(text),
			"attachments", len(attachments),
		)
		onMessage(channel.InboundMessage{
			Channel:     "qq",
			BotID:       c.cfg.ID,
			AgentID:     c.cfg.AgentID,
			MessageID:   msgID,
			SenderID:    openID,
			ReplyTarget: openID,
			Text:        text,
			RawText:     ev.Content,
			Attachments: attachments,
			ReceivedAt:  receivedAt,
			ReplyAnchor: msgID,
			IsGroup:     false,
		})
	case "GROUP_AT_MESSAGE_CREATE":
		var ev groupAtMessageEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			slog.Warn("decode qq group message failed", "botId", c.cfg.ID, "error", err)
			return
		}
		msgID := strings.TrimSpace(ev.ID)
		groupID := strings.TrimSpace(ev.GroupOpenID)
		memberID := strings.TrimSpace(ev.Author.MemberOpenID)
		text := stripLeadingMentions(ev.Content)
		attachments := convertAttachments(ev.Attachments)
		if msgID == "" || groupID == "" || memberID == "" || (text == "" && len(attachments) == 0) {
			return
		}
		if !state.dedup.Mark(msgID) {
			return
		}
		now := time.Now()
		c.RecordInboundMsg(msgID, now)
		receivedAt := parseEventTimestamp(ev.Timestamp, now.UTC())
		slog.Info(
			"qq inbound group message",
			"botId", c.cfg.ID,
			"groupOpenId", groupID,
			"msgId", msgID,
			"chars", utf8.RuneCountInString(text),
			"attachments", len(attachments),
		)
		onMessage(channel.InboundMessage{
			Channel:     "qq",
			BotID:       c.cfg.ID,
			AgentID:     c.cfg.AgentID,
			MessageID:   msgID,
			SenderID:    memberID,
			ReplyTarget: groupID,
			GroupID:     groupID,
			Text:        text,
			RawText:     ev.Content,
			Attachments: attachments,
			ReceivedAt:  receivedAt,
			ReplyAnchor: msgID,
			IsGroup:     true,
		})
	}
}

func parseEventTimestamp(raw string, fallback time.Time) time.Time {
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return parsed.UTC()
	}
	return fallback
}

func convertAttachments(raw []qqAttachment) []channel.Attachment {
	if len(raw) == 0 {
		return nil
	}
	out := make([]channel.Attachment, 0, len(raw))
	for _, item := range raw {
		u := strings.TrimSpace(item.URL)
		name := strings.TrimSpace(item.Filename)
		mime := strings.TrimSpace(item.ContentType)
		if u == "" && name == "" {
			continue
		}
		out = append(out, channel.Attachment{
			Kind:     attachmentKind(mime),
			MimeType: mime,
			URL:      u,
			FileName: name,
			Size:     item.Size,
			Width:    item.Width,
			Height:   item.Height,
		})
	}
	return out
}

func attachmentKind(mimeType string) string {
	lower := strings.ToLower(mimeType)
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

func stripLeadingMentions(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		end, ok := matchMentionTagAtStart(s)
		if !ok {
			return s
		}
		s = strings.TrimSpace(s[end:])
	}
}

// StripAllMentions 移除文本中所有 QQ 协议级 <@!...>/<@...> 提及标签并归一水平空白，供跨机器人多 @ 去重键使用。
func StripAllMentions(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == '<' {
			if end, ok := matchMentionTagAtStart(raw[i:]); ok {
				b.WriteByte(' ')
				i += end
				continue
			}
		}
		b.WriteByte(raw[i])
		i++
	}
	return normalizeHorizontalSpace(b.String())
}

// matchMentionTagAtStart 检查 s 是否以合法的 "<@!...>" 或 "<@...>" 提及标签开头并返回其结束字节偏移。
func matchMentionTagAtStart(s string) (int, bool) {
	if !strings.HasPrefix(s, "<@") {
		return 0, false
	}
	idx := 2
	if idx < len(s) && s[idx] == '!' {
		idx++
	}
	start := idx
	for idx < len(s) {
		r, size := utf8.DecodeRuneInString(s[idx:])
		if r == '>' {
			if idx > start {
				return idx + size, true
			}
			return 0, false
		}
		if r == '<' || unicode.IsSpace(r) {
			return 0, false
		}
		idx += size
	}
	return 0, false
}

func normalizeHorizontalSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pendingSpace := false
	lineStart := true
	for _, r := range s {
		if r == '\r' {
			continue
		}
		if r == '\n' {
			b.WriteByte('\n')
			pendingSpace = false
			lineStart = true
			continue
		}
		if unicode.IsSpace(r) {
			if !lineStart {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
		lineStart = false
	}
	return strings.TrimSpace(b.String())
}

func (c *Client) fetchGatewayURL(ctx context.Context) (string, error) {
	body, err := c.doAPI(ctx, http.MethodGet, c.apiBase+"/gateway", nil)
	if err != nil {
		return "", fmt.Errorf("fetch qq gateway url: %w", err)
	}
	var resp struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || strings.TrimSpace(resp.URL) == "" {
		return "", fmt.Errorf("invalid qq gateway response: %w", err)
	}
	return resp.URL, nil
}

func readWSPayload(ctx context.Context, conn *websocket.Conn) (wsPayload, error) {
	_, data, err := conn.Read(ctx)
	if err != nil {
		return wsPayload{}, err
	}
	var payload wsPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return wsPayload{}, fmt.Errorf("decode qq ws frame: %w", err)
	}
	return payload, nil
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

func (d *msgDedup) Mark(id string) bool {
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
