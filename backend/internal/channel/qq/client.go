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

	// passiveAnchorTTL 是被动回复 msg_id 的本地安全有效期（预留 30 秒缓冲应对时钟偏差）。
	passiveAnchorTTL = 4*time.Minute + 30*time.Second
	// maxPassiveReplies 是单个被动回复 msg_id 允许的最大回复次数（msg_seq 1..5）。
	maxPassiveReplies = 5

	tokenEndpoint      = "https://bots.qq.com/app/getAppAccessToken"
	prodAPIBase        = "https://api.bot.qq.com"
	sandboxAPIBase     = "https://sandbox.api.sgroup.qq.com"
	tokenRefreshMargin = 5 * time.Minute
	requestTimeout     = 20 * time.Second
	maxBodyBytes       = 1 << 20
	passiveCacheCap    = 256
)

var (
	// errPassiveAnchorUnavailable 表示当前不存在未过期且有剩余配额的被动回复锚点。
	errPassiveAnchorUnavailable = errors.New("qq passive anchor expired or exhausted")
	// errStreamTextTooLong 表示流式帧文本超出了 QQ 单条消息字符上限。
	errStreamTextTooLong = errors.New("qq stream message exceeds max rune limit")
)

type apiError struct {
	statusCode int
	code       int
	message    string
}

func (e *apiError) Error() string {
	if e.code != 0 || e.message != "" {
		return fmt.Sprintf("qq api HTTP %d (code %d): %s", e.statusCode, e.code, e.message)
	}
	return fmt.Sprintf("qq api returned HTTP %d", e.statusCode)
}

func isAPIRejection(err error) bool {
	_, ok := errors.AsType[*apiError](err)
	return ok
}

// tokenProvider 负责单个 QQ 机器人的 AppAccessToken 缓存、5 分钟提前续期与无锁 I/O 单飞刷新。
type tokenProvider struct {
	appID        string
	clientSecret string
	httpClient   *http.Client

	mu       sync.Mutex
	tokenVal string
	expiry   time.Time
	inflight chan struct{}
}

// newTokenProvider 构造指定 QQ 机器人凭据的访问令牌提供器。
func newTokenProvider(appID, clientSecret string, httpClient *http.Client) *tokenProvider {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &tokenProvider{
		appID:        appID,
		clientSecret: clientSecret,
		httpClient:   httpClient,
	}
}

// token 返回未临期的缓存访问令牌；到期前 5 分钟自动单飞刷新，持有锁期间不执行网络 I/O。
func (p *tokenProvider) token(ctx context.Context) (string, error) {
	for {
		p.mu.Lock()
		if p.tokenVal != "" && time.Now().Add(tokenRefreshMargin).Before(p.expiry) {
			tok := p.tokenVal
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
			p.tokenVal = tok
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

// invalidate 使过期的访问令牌失效；若传入 staleToken，仅在缓存令牌与之匹配时清空，避免误清刚刷新的令牌。
func (p *tokenProvider) invalidate(staleToken string) {
	p.mu.Lock()
	if staleToken == "" || p.tokenVal == staleToken {
		p.tokenVal = ""
		p.expiry = time.Time{}
	}
	p.mu.Unlock()
}

func (p *tokenProvider) fetchToken(ctx context.Context) (string, time.Duration, error) {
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

// client 封装单个 QQ 官方机器人的 v2 HTTP API 客户端、Markdown 能力探测缓存与被动回复配额跟踪。
type client struct {
	cfg        config.QQBotConfig
	apiBase    string
	httpClient *http.Client
	tokens     *tokenProvider

	markdownDisabled atomic.Bool

	passiveMu    sync.Mutex
	passiveSlots map[string]*passiveSlot
	passiveOrder []string
}

// newClient 构造单个 QQ 官方机器人客户端实例。
func newClient(cfg config.QQBotConfig, httpClient *http.Client) *client {
	apiBase := prodAPIBase
	if cfg.Sandbox {
		apiBase = sandboxAPIBase
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &client{
		cfg:          cfg,
		apiBase:      apiBase,
		httpClient:   httpClient,
		tokens:       newTokenProvider(cfg.AppID, cfg.ClientSecret, httpClient),
		passiveSlots: make(map[string]*passiveSlot),
	}
	if cfg.Markdown == config.QQMarkdownOff {
		c.markdownDisabled.Store(true)
	}
	return c
}

// botID 返回机器人配置 ID。
func (c *client) botID() string { return c.cfg.ID }

// recordInboundMsg 记录入站消息 ID 的本地接收时间，供被动回复窗口（4m30s / 5 次）校验使用。
func (c *client) recordInboundMsg(msgID string, receivedAt time.Time) {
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

// reservePassiveSeq 为指定 msgID 申请下一个被动回复序号（1..5）；若锚点过期或耗尽则返回 false。
func (c *client) reservePassiveSeq(msgID string) (int, bool) {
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
	if now.Sub(slot.receivedAt) >= passiveAnchorTTL || slot.usedSeq >= maxPassiveReplies {
		return 0, false
	}
	slot.usedSeq++
	return slot.usedSeq, true
}

// advancePassiveSeq 将指定 msgID 的已用序号同步至不低于 seq，保持与 roomAnchorPool 状态一致。
func (c *client) advancePassiveSeq(msgID string, seq int) {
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

// usedPassiveSeq 返回指定 msgID 当前已消耗的被动回复序号。
func (c *client) usedPassiveSeq(msgID string) int {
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

func (c *client) insertPassiveSlotLocked(msgID string, slot *passiveSlot) {
	if len(c.passiveOrder) >= passiveCacheCap {
		oldest := c.passiveOrder[0]
		c.passiveOrder = c.passiveOrder[1:]
		delete(c.passiveSlots, oldest)
	}
	c.passiveSlots[msgID] = slot
	c.passiveOrder = append(c.passiveOrder, msgID)
}

func (c *client) shouldTryMarkdown() bool {
	if c.cfg.Markdown == config.QQMarkdownOff {
		return false
	}
	if c.cfg.Markdown == config.QQMarkdownOn {
		return true
	}
	return !c.markdownDisabled.Load()
}

func (c *client) recordMarkdownRejection() {
	if c.cfg.Markdown == config.QQMarkdownAuto {
		if !c.markdownDisabled.Swap(true) {
			slog.Info("qq markdown rejected in auto mode; caching plain text fallback", "botId", c.cfg.ID)
		}
	}
}

// sendC2C 向指定单聊 user_openid 发送消息；被动锚点过期或耗尽时平滑降级为主动单聊推送。
func (c *client) sendC2C(ctx context.Context, openID, text, replyAnchor string) error {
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
			if reserved, ok := c.reservePassiveSeq(replyAnchor); ok {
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
				return c.reservePassiveSeq(msgID)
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

// sendGroup 向指定群聊 group_openid 发送消息；锚点失效时仅在 allowProactiveFallback 为 true 时走主动推送。
func (c *client) sendGroup(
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
			if seq, ok := c.reservePassiveSeq(replyAnchor); ok {
				retrySeq := func() (int, bool) {
					return c.reservePassiveSeq(replyAnchor)
				}
				if err := c.sendGroupPassiveChunk(ctx, groupOpenID, chunk, replyAnchor, seq, retrySeq); err != nil {
					return err
				}
				continue
			}
		}
		if !allowProactiveFallback {
			return errPassiveAnchorUnavailable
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

func (c *client) sendGroupPassiveChunk(
	ctx context.Context,
	groupOpenID string,
	chunk string,
	msgID string,
	seq int,
	reserveRetrySeq func() (int, bool),
) error {
	return c.sendMessageChunk(ctx, true, groupOpenID, chunk, msgID, seq, reserveRetrySeq)
}

func (c *client) sendGroupProactiveChunk(ctx context.Context, groupOpenID, chunk string) error {
	return c.sendMessageChunk(ctx, true, groupOpenID, chunk, "", 0, nil)
}

// beginC2CStream 为带有效被动锚点的单聊消息开启 C2C 原生流式输出句柄；关闭流式或锚点失效时返回 nil。
func (c *client) beginC2CStream(openID, replyAnchor string) channel.StreamWriter {
	openID = strings.TrimSpace(openID)
	replyAnchor = strings.TrimSpace(replyAnchor)
	if !c.cfg.Stream || openID == "" || replyAnchor == "" {
		return nil
	}
	seq, ok := c.reservePassiveSeq(replyAnchor)
	if !ok {
		return nil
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
	}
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

func (c *client) sendMessageChunk(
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

func (c *client) postC2CMessage(ctx context.Context, openID string, payload qqMessageRequest) error {
	endpoint := fmt.Sprintf("%s/v2/users/%s/messages", c.apiBase, url.PathEscape(openID))
	_, err := c.doAPI(ctx, http.MethodPost, endpoint, payload)
	return err
}

func (c *client) postGroupMessage(ctx context.Context, groupOpenID string, payload qqMessageRequest) error {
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
	client      *client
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
		return errStreamTextTooLong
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

func (c *client) doAPI(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	body, status, usedToken, err := c.doAPIOnce(ctx, method, endpoint, payload)
	if status == http.StatusUnauthorized {
		c.tokens.invalidate(usedToken)
		body, _, _, err = c.doAPIOnce(ctx, method, endpoint, payload)
	}
	return body, err
}

func (c *client) doAPIOnce(ctx context.Context, method, endpoint string, payload any) ([]byte, int, string, error) {
	token, err := c.tokens.token(ctx)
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
			statusCode: resp.StatusCode,
			code:       parsed.Code,
			message:    parsed.Message,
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
