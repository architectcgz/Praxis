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

type c2cMessageEvent struct {
	ID        string `json:"id"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
	Author    struct {
		UserOpenID string `json:"user_openid"`
	} `json:"author"`
}

type groupAtMessageEvent struct {
	ID          string `json:"id"`
	Content     string `json:"content"`
	Timestamp   string `json:"timestamp"`
	GroupOpenID string `json:"group_openid"`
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

// Run 维持 QQ 官方机器人 WebSocket 长连接、心跳、断线重连与 C2C 单聊事件分发，直至 ctx 取消。
func (c *Channel) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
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
		slog.Warn("qq gateway disconnected; scheduling reconnect", "delay", backoff, "error", err)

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

func (c *Channel) runGatewayOnce(
	ctx context.Context,
	state *gatewaySession,
	onMessage func(channel.InboundMessage),
) error {
	wsURL, err := c.fetchGatewayURL(ctx)
	if err != nil {
		return err
	}
	token, err := c.getAccessToken(ctx)
	if err != nil {
		return err
	}

	slog.Info("qq gateway connecting")
	dialCtx, cancelDial := context.WithTimeout(ctx, qqRequestTimeout)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
	})
	cancelDial()
	if err != nil {
		return fmt.Errorf("dial qq gateway: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(2 << 20)

	// 读取首帧 Hello 以获取心跳周期。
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
		wCtx, cancel := context.WithTimeout(connCtx, 10*time.Second)
		defer cancel()
		return conn.Write(wCtx, websocket.MessageText, encoded)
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
				var seqVal any
				if state.hasSeq.Load() {
					seqVal = state.lastSeq.Load()
				}
				if err := writeJSON(map[string]any{
					"op": opHeartbeat,
					"d":  seqVal,
				}); err != nil {
					slog.Warn("qq gateway heartbeat send failed", "error", err)
					cancelConn()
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
			return err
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
		}
	}
}

func (c *Channel) handleDispatch(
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
			slog.Info("qq gateway connected and ready")
		}
	case "RESUMED":
		slog.Info("qq gateway session resumed")
	case "C2C_MESSAGE_CREATE":
		var ev c2cMessageEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			slog.Warn("decode qq c2c message failed", "error", err)
			return
		}
		msgID := strings.TrimSpace(ev.ID)
		openID := strings.TrimSpace(ev.Author.UserOpenID)
		text := strings.TrimSpace(ev.Content)
		if msgID == "" || openID == "" || text == "" {
			return
		}
		if !state.dedup.Mark(msgID) {
			return
		}
		receivedAt := time.Now().UTC()
		if parsed, err := time.Parse(time.RFC3339, ev.Timestamp); err == nil {
			receivedAt = parsed.UTC()
		}
		slog.Info("qq inbound message", "msgId", msgID, "chars", len([]rune(text)))
		onMessage(channel.InboundMessage{
			Channel:     c.Name(),
			MessageID:   msgID,
			SenderID:    openID,
			ReplyTarget: openID,
			Text:        text,
			ReceivedAt:  receivedAt,
			ReplyAnchor: msgID,
		})
	case "GROUP_AT_MESSAGE_CREATE":
		var ev groupAtMessageEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			slog.Warn("decode qq group message failed", "error", err)
			return
		}
		msgID := strings.TrimSpace(ev.ID)
		groupID := strings.TrimSpace(ev.GroupOpenID)
		memberID := strings.TrimSpace(ev.Author.MemberOpenID)
		text := stripLeadingMention(ev.Content)
		if msgID == "" || groupID == "" || memberID == "" || text == "" {
			return
		}
		if !state.dedup.Mark(msgID) {
			return
		}
		receivedAt := time.Now().UTC()
		if parsed, err := time.Parse(time.RFC3339, ev.Timestamp); err == nil {
			receivedAt = parsed.UTC()
		}
		slog.Info("qq inbound group message", "groupOpenId", groupID, "msgId", msgID, "chars", len([]rune(text)))
		onMessage(channel.InboundMessage{
			Channel:     c.Name(),
			MessageID:   msgID,
			SenderID:    memberID,
			ReplyTarget: targetGroupPrefix + groupID,
			GroupID:     groupID,
			Text:        text,
			ReceivedAt:  receivedAt,
			ReplyAnchor: msgID,
		})
	}
}

func stripLeadingMention(raw string) string {
	s := strings.TrimSpace(raw)
	for strings.HasPrefix(s, "<@") {
		end := strings.IndexByte(s, '>')
		if end < 0 {
			break
		}
		s = strings.TrimSpace(s[end+1:])
	}
	return s
}

func (c *Channel) fetchGatewayURL(ctx context.Context) (string, error) {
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
