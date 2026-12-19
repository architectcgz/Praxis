// Package qq 实现腾讯 QQ 开放平台官方机器人 v2 协议，支持多机器人凭据、WebSocket 长连接与群聊被动锚点池。
package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"praxis/internal/channel"
	"praxis/internal/config"
)

const (
	// MaxMessageRunes 是 QQ 开放平台单条文本或流式消息的安全字符上限。
	MaxMessageRunes = 1800
	// PassiveAnchorTTL 是被动回复 msg_id 的本地安全有效期（预留 30 秒缓冲应对时钟偏差）。
	PassiveAnchorTTL = 4*time.Minute + 30*time.Second
	// MaxPassiveReplies 是单个被动回复 msg_id 允许的最大回复次数（msg_seq 1..5）。
	MaxPassiveReplies = 5

	tokenEndpoint      = "https://bots.qq.com/app/getAppAccessToken"
	prodAPIBase        = "https://api.bot.qq.com"
	sandboxAPIBase     = "https://sandbox.api.sgroup.qq.com"
	tokenRefreshMargin = 5 * time.Minute
	requestTimeout     = 20 * time.Second
	maxBodyBytes       = 1 << 20
	passiveCacheCap    = 256
)

var (
	// ErrPassiveAnchorUnavailable 表示当前不存在未过期且有剩余配额的被动回复锚点。
	ErrPassiveAnchorUnavailable = errors.New("qq passive anchor expired or exhausted")
	// ErrStreamTextTooLong 表示流式帧文本超出了 QQ 单条消息字符上限。
	ErrStreamTextTooLong = errors.New("qq stream message exceeds max rune limit")
)

type apiError struct {
	StatusCode int
	Code       int
	Message    string
}

func (e *apiError) Error() string {
	if e.Code != 0 || e.Message != "" {
		return fmt.Sprintf("qq api HTTP %d (code %d): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("qq api returned HTTP %d", e.StatusCode)
}

func isAPIRejection(err error) bool {
	_, ok := errors.AsType[*apiError](err)
	return ok
}

// TokenProvider 负责单个 QQ 机器人的 AppAccessToken 缓存、5 分钟提前续期与无锁 I/O 单飞刷新。
type TokenProvider struct {
	appID        string
	clientSecret string
	httpClient   *http.Client

	mu       sync.Mutex
	token    string
	expiry   time.Time
	inflight chan struct{}
}

// NewTokenProvider 构造指定 QQ 机器人凭据的访问令牌提供器。
func NewTokenProvider(appID, clientSecret string, httpClient *http.Client) *TokenProvider {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &TokenProvider{
		appID:        appID,
		clientSecret: clientSecret,
		httpClient:   httpClient,
	}
}

// Token 返回未临期的缓存访问令牌；到期前 5 分钟自动单飞刷新，持有锁期间不执行网络 I/O。
func (p *TokenProvider) Token(ctx context.Context) (string, error) {
	for {
		p.mu.Lock()
		if p.token != "" && time.Now().Add(tokenRefreshMargin).Before(p.expiry) {
			tok := p.token
			p.mu.Unlock()
			return tok, nil
		}
		if p.inflight != nil {
			wait := p.inflight
			p.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		done := make(chan struct{})
		p.inflight = done
		p.mu.Unlock()

		tok, ttl, err := p.fetchToken(ctx)

		p.mu.Lock()
		if err == nil {
			p.token = tok
			p.expiry = time.Now().Add(ttl)
		}
		p.inflight = nil
		close(done)
		p.mu.Unlock()
		if err != nil {
			return "", err
		}
		return tok, nil
	}
}

// Invalidate 使过期的访问令牌失效；若传入 staleToken，仅在缓存令牌与之匹配时清空，避免误清刚刷新的令牌。
func (p *TokenProvider) Invalidate(staleToken string) {
	p.mu.Lock()
	if staleToken == "" || p.token == staleToken {
		p.token = ""
		p.expiry = time.Time{}
	}
	p.mu.Unlock()
}

func (p *TokenProvider) fetchToken(ctx context.Context) (string, time.Duration, error) {
	reqBody, err := json.Marshal(struct {
		AppID        string `json:"appId"`
		ClientSecret string `json:"clientSecret"`
	}{
		AppID:        p.appID,
		ClientSecret: p.clientSecret,
	})
	if err != nil {
		return "", 0, fmt.Errorf("encode qq token request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, tokenEndpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", 0, fmt.Errorf("build qq token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("request qq access token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", 0, fmt.Errorf("read qq token response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", 0, fmt.Errorf("qq token endpoint returned HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", 0, fmt.Errorf("decode qq token response: %w", err)
	}
	token := strings.TrimSpace(parsed.AccessToken)
	if token == "" {
		return "", 0, errors.New("qq token endpoint returned empty access_token")
	}
	ttl := time.Duration(parseFlexibleSeconds(parsed.ExpiresIn, 7200)) * time.Second
	return token, ttl, nil
}

type passiveSlot struct {
	receivedAt time.Time
	usedSeq    int
}

// Client 封装单个 QQ 官方机器人的 v2 HTTP API 客户端、Markdown 能力探测缓存与被动回复配额跟踪。
type Client struct {
	cfg        config.QQBotConfig
	apiBase    string
	httpClient *http.Client
	tokens     *TokenProvider

	markdownDisabled atomic.Bool

	passiveMu    sync.Mutex
	passiveSlots map[string]*passiveSlot
	passiveOrder []string
}

// NewClient 构造单个 QQ 官方机器人客户端实例。
func NewClient(cfg config.QQBotConfig, httpClient *http.Client) *Client {
	apiBase := prodAPIBase
	if cfg.Sandbox {
		apiBase = sandboxAPIBase
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &Client{
		cfg:          cfg,
		apiBase:      apiBase,
		httpClient:   httpClient,
		tokens:       NewTokenProvider(cfg.AppID, cfg.ClientSecret, httpClient),
		passiveSlots: make(map[string]*passiveSlot),
	}
	if cfg.Markdown == config.QQMarkdownOff {
		c.markdownDisabled.Store(true)
	}
	return c
}

// BotID 返回机器人配置 ID。
func (c *Client) BotID() string { return c.cfg.ID }

// AgentID 返回机器人绑定的智能体 ID。
func (c *Client) AgentID() string { return c.cfg.AgentID }

// Config 返回当前机器人的只读配置副本。
func (c *Client) Config() config.QQBotConfig { return c.cfg }

// RecordInboundMsg 记录入站消息 ID 的本地接收时间，供被动回复窗口（4m30s / 5 次）校验使用。
func (c *Client) RecordInboundMsg(msgID string, receivedAt time.Time) {
	if msgID == "" {
		return
	}
	now := time.Now()
	if receivedAt.IsZero() || receivedAt.After(now) {
		receivedAt = now
	}
	c.passiveMu.Lock()
	defer c.passiveMu.Unlock()
	if _, exists := c.passiveSlots[msgID]; exists {
		return
	}
	c.insertPassiveSlotLocked(msgID, &passiveSlot{
		receivedAt: receivedAt,
	})
}

// ReservePassiveSeq 为指定 msgID 申请下一个被动回复序号（1..5）；若锚点过期或耗尽则返回 false。
func (c *Client) ReservePassiveSeq(msgID string) (int, bool) {
	if msgID == "" {
		return 0, false
	}
	now := time.Now()
	c.passiveMu.Lock()
	defer c.passiveMu.Unlock()

	slot, ok := c.passiveSlots[msgID]
	if !ok {
		slot = &passiveSlot{
			receivedAt: now,
			usedSeq:    1,
		}
		c.insertPassiveSlotLocked(msgID, slot)
		return 1, true
	}
	if now.Sub(slot.receivedAt) >= PassiveAnchorTTL || slot.usedSeq >= MaxPassiveReplies {
		return 0, false
	}
	slot.usedSeq++
	return slot.usedSeq, true
}

// AdvancePassiveSeq 将指定 msgID 的已用序号同步至不低于 seq，保持与 RoomAnchorPool 状态一致。
func (c *Client) AdvancePassiveSeq(msgID string, seq int) {
	if msgID == "" || seq <= 0 {
		return
	}
	now := time.Now()
	c.passiveMu.Lock()
	defer c.passiveMu.Unlock()
	slot, ok := c.passiveSlots[msgID]
	if !ok {
		c.insertPassiveSlotLocked(msgID, &passiveSlot{
			receivedAt: now,
			usedSeq:    seq,
		})
		return
	}
	if seq > slot.usedSeq {
		slot.usedSeq = seq
	}
}

// UsedPassiveSeq 返回指定 msgID 当前已消耗的被动回复序号。
func (c *Client) UsedPassiveSeq(msgID string) int {
	if msgID == "" {
		return 0
	}
	c.passiveMu.Lock()
	defer c.passiveMu.Unlock()
	if slot, ok := c.passiveSlots[msgID]; ok {
		return slot.usedSeq
	}
	return 0
}

func (c *Client) insertPassiveSlotLocked(msgID string, slot *passiveSlot) {
	if len(c.passiveOrder) >= passiveCacheCap {
		oldest := c.passiveOrder[0]
		c.passiveOrder = c.passiveOrder[1:]
		delete(c.passiveSlots, oldest)
	}
	c.passiveSlots[msgID] = slot
	c.passiveOrder = append(c.passiveOrder, msgID)
}

func (c *Client) shouldTryMarkdown() bool {
	if c.cfg.Markdown == config.QQMarkdownOff {
		return false
	}
	if c.cfg.Markdown == config.QQMarkdownOn {
		return true
	}
	return !c.markdownDisabled.Load()
}

func (c *Client) recordMarkdownRejection() {
	if c.cfg.Markdown == config.QQMarkdownAuto {
		if !c.markdownDisabled.Swap(true) {
			slog.Info("qq markdown rejected in auto mode; caching plain text fallback", "botId", c.cfg.ID)
		}
	}
}

// SendC2C 向指定单聊 user_openid 发送消息；被动锚点过期或耗尽时平滑降级为主动单聊推送。
func (c *Client) SendC2C(ctx context.Context, openID, text, replyAnchor string) error {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return errors.New("qq c2c open_id is empty")
	}
	chunks := channel.SplitChunks(text, MaxMessageRunes)
	if len(chunks) == 0 {
		return nil
	}
	proactiveUsed := replyAnchor == ""
	for _, chunk := range chunks {
		msgID := ""
		seq := 0
		if replyAnchor != "" {
			if reserved, ok := c.ReservePassiveSeq(replyAnchor); ok {
				msgID = replyAnchor
				seq = reserved
			} else {
				if !proactiveUsed {
					slog.Warn(
						"qq c2c passive anchor expired or exhausted; falling back to proactive send",
						"botId", c.cfg.ID,
					)
					proactiveUsed = true
				}
			}
		}
		var retrySeq func() (int, bool)
		if msgID != "" {
			retrySeq = func() (int, bool) {
				return c.ReservePassiveSeq(msgID)
			}
		}
		if err := c.sendMessageChunk(ctx, false, openID, chunk, msgID, seq, retrySeq); err != nil {
			return err
		}
	}
	slog.Info(
		"qq c2c message sent",
		"botId", c.cfg.ID,
		"proactive", proactiveUsed,
		"chunks", len(chunks),
		"chars", utf8.RuneCountInString(text),
	)
	return nil
}

// SendGroup 向指定群聊 group_openid 发送消息；锚点失效时仅在 allowProactiveFallback 为 true 时走主动推送。
func (c *Client) SendGroup(
	ctx context.Context,
	groupOpenID string,
	text string,
	replyAnchor string,
	allowProactiveFallback bool,
) error {
	groupOpenID = strings.TrimSpace(groupOpenID)
	if groupOpenID == "" {
		return errors.New("qq group_openid is empty")
	}
	chunks := channel.SplitChunks(text, MaxMessageRunes)
	if len(chunks) == 0 {
		return nil
	}
	proactiveUsed := false
	for _, chunk := range chunks {
		if replyAnchor != "" {
			if seq, ok := c.ReservePassiveSeq(replyAnchor); ok {
				retrySeq := func() (int, bool) {
					return c.ReservePassiveSeq(replyAnchor)
				}
				if err := c.sendGroupPassiveChunk(ctx, groupOpenID, chunk, replyAnchor, seq, retrySeq); err != nil {
					return err
				}
				continue
			}
		}
		if !allowProactiveFallback {
			return ErrPassiveAnchorUnavailable
		}
		if !proactiveUsed && replyAnchor != "" {
			slog.Warn(
				"qq group passive anchor expired or exhausted; using proactive fallback",
				"botId", c.cfg.ID,
			)
		}
		proactiveUsed = true
		if err := c.sendGroupProactiveChunk(ctx, groupOpenID, chunk); err != nil {
			return err
		}
	}
	slog.Info(
		"qq group message sent",
		"botId", c.cfg.ID,
		"proactive", proactiveUsed,
		"chunks", len(chunks),
		"chars", utf8.RuneCountInString(text),
	)
	return nil
}

func (c *Client) sendGroupPassiveChunk(
	ctx context.Context,
	groupOpenID string,
	chunk string,
	msgID string,
	seq int,
	reserveRetrySeq func() (int, bool),
) error {
	return c.sendMessageChunk(ctx, true, groupOpenID, chunk, msgID, seq, reserveRetrySeq)
}

func (c *Client) sendGroupProactiveChunk(ctx context.Context, groupOpenID, chunk string) error {
	return c.sendMessageChunk(ctx, true, groupOpenID, chunk, "", 0, nil)
}

// BeginC2CStream 为带有效被动锚点的单聊消息开启 C2C 原生流式输出句柄；关闭流式或锚点失效时返回 nil。
func (c *Client) BeginC2CStream(_ context.Context, openID, replyAnchor string) (channel.StreamWriter, error) {
	openID = strings.TrimSpace(openID)
	replyAnchor = strings.TrimSpace(replyAnchor)
	if !c.cfg.Stream || openID == "" || replyAnchor == "" {
		return nil, nil
	}
	seq, ok := c.ReservePassiveSeq(replyAnchor)
	if !ok {
		return nil, nil
	}
	contentType := "text"
	if c.shouldTryMarkdown() {
		contentType = "markdown"
	}
	return &c2cStream{
		client:      c,
		openID:      openID,
		msgID:       replyAnchor,
		msgSeq:      seq,
		contentType: contentType,
	}, nil
}

type qqMarkdown struct {
	Content string `json:"content"`
}

type qqMessageRequest struct {
	MsgType  int         `json:"msg_type"`
	Content  string      `json:"content,omitempty"`
	Markdown *qqMarkdown `json:"markdown,omitempty"`
	MsgID    string      `json:"msg_id,omitempty"`
	MsgSeq   int         `json:"msg_seq,omitempty"`
}

func (c *Client) sendMessageChunk(
	ctx context.Context,
	isGroup bool,
	targetOpenID string,
	text string,
	msgID string,
	seq int,
	reserveRetrySeq func() (int, bool),
) error {
	post := func(payload qqMessageRequest) error {
		if isGroup {
			return c.postGroupMessage(ctx, targetOpenID, payload)
		}
		return c.postC2CMessage(ctx, targetOpenID, payload)
	}
	if c.shouldTryMarkdown() {
		err := post(qqMessageRequest{
			MsgType:  2,
			Markdown: &qqMarkdown{Content: text},
			MsgID:    msgID,
			MsgSeq:   seq,
		})
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !isAPIRejection(err) {
			return err
		}
		// 平台拒绝 Markdown 渲染时记录探测结果并立即降级纯文本重试，避免丢消息。
		c.recordMarkdownRejection()
		slog.Warn(
			"qq markdown send rejected; retrying as plain text",
			"botId", c.cfg.ID,
			"group", isGroup,
			"error", err,
		)
		if msgID != "" && reserveRetrySeq != nil {
			if nextSeq, ok := reserveRetrySeq(); ok {
				seq = nextSeq
			}
		}
	}
	return post(qqMessageRequest{
		MsgType: 0,
		Content: text,
		MsgID:   msgID,
		MsgSeq:  seq,
	})
}

func (c *Client) postC2CMessage(ctx context.Context, openID string, payload qqMessageRequest) error {
	endpoint := fmt.Sprintf("%s/v2/users/%s/messages", c.apiBase, url.PathEscape(openID))
	_, err := c.doAPI(ctx, http.MethodPost, endpoint, payload)
	return err
}

func (c *Client) postGroupMessage(ctx context.Context, groupOpenID string, payload qqMessageRequest) error {
	endpoint := fmt.Sprintf("%s/v2/groups/%s/messages", c.apiBase, url.PathEscape(groupOpenID))
	_, err := c.doAPI(ctx, http.MethodPost, endpoint, payload)
	return err
}

type c2cStreamRequest struct {
	InputMode   string `json:"input_mode"`
	InputState  int    `json:"input_state"`
	ContentType string `json:"content_type"`
	ContentRaw  string `json:"content_raw"`
	MsgID       string `json:"msg_id"`
	StreamMsgID string `json:"stream_msg_id,omitempty"`
	MsgSeq      int    `json:"msg_seq"`
	Index       int    `json:"index"`
}

type c2cStreamResponse struct {
	ID string `json:"id"`
}

type c2cStream struct {
	client      *Client
	openID      string
	msgID       string
	msgSeq      int
	contentType string
	streamMsgID string
	index       int
}

func (s *c2cStream) Update(ctx context.Context, fullText string) error {
	return s.push(ctx, fullText, 1)
}

func (s *c2cStream) Finish(ctx context.Context, finalText string) error {
	return s.push(ctx, finalText, 10)
}

func (s *c2cStream) push(ctx context.Context, text string, inputState int) error {
	if utf8.RuneCountInString(text) > MaxMessageRunes {
		return ErrStreamTextTooLong
	}
	body, err := s.postFrame(ctx, text, inputState)
	if err != nil && s.index == 0 && s.contentType == "markdown" && ctx.Err() == nil && isAPIRejection(err) {
		s.client.recordMarkdownRejection()
		slog.Warn(
			"qq c2c stream frame 0 rejected markdown; retrying with text",
			"botId", s.client.cfg.ID,
			"error", err,
		)
		s.contentType = "text"
		body, err = s.postFrame(ctx, text, inputState)
	}
	if err != nil {
		return err
	}
	if s.streamMsgID == "" && len(body) > 0 {
		var resp c2cStreamResponse
		if json.Unmarshal(body, &resp) == nil && resp.ID != "" {
			s.streamMsgID = resp.ID
		}
	}
	if inputState == 10 {
		slog.Info(
			"qq c2c stream finished",
			"botId", s.client.cfg.ID,
			"frames", s.index+1,
			"chars", utf8.RuneCountInString(text),
		)
	}
	s.index++
	return nil
}

func (s *c2cStream) postFrame(ctx context.Context, text string, inputState int) ([]byte, error) {
	payload := c2cStreamRequest{
		InputMode:   "replace",
		InputState:  inputState,
		ContentType: s.contentType,
		ContentRaw:  text,
		MsgID:       s.msgID,
		StreamMsgID: s.streamMsgID,
		MsgSeq:      s.msgSeq,
		Index:       s.index,
	}
	endpoint := fmt.Sprintf("%s/v2/users/%s/stream_messages", s.client.apiBase, url.PathEscape(s.openID))
	return s.client.doAPI(ctx, http.MethodPost, endpoint, payload)
}

func (c *Client) doAPI(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	body, status, usedToken, err := c.doAPIOnce(ctx, method, endpoint, payload)
	if status == http.StatusUnauthorized {
		c.tokens.Invalidate(usedToken)
		body, _, _, err = c.doAPIOnce(ctx, method, endpoint, payload)
	}
	return body, err
}

func (c *Client) doAPIOnce(ctx context.Context, method, endpoint string, payload any) ([]byte, int, string, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, 0, "", err
	}
	var reader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, token, fmt.Errorf("encode qq api payload: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, reader)
	if err != nil {
		return nil, 0, token, fmt.Errorf("build qq api request: %w", err)
	}
	req.Header.Set("Authorization", "QQBot "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, token, fmt.Errorf("call qq api: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, token, fmt.Errorf("read qq api response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var parsed struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBody, &parsed)
		return respBody, resp.StatusCode, token, &apiError{
			StatusCode: resp.StatusCode,
			Code:       parsed.Code,
			Message:    parsed.Message,
		}
	}
	return respBody, resp.StatusCode, token, nil
}

func parseFlexibleSeconds(raw json.RawMessage, fallback int) int {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return fallback
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 {
				return n
			}
		}
		return fallback
	}
	var n int
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n
	}
	return fallback
}
