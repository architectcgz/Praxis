// Package qq 实现腾讯 QQ 开放平台官方机器人 v2 单机器人协议，支持 WebSocket 长连接、被动回复与 C2C 流式输出。
package qq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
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

	tokenEndpoint       = "https://bots.qq.com/app/getAppAccessToken"
	prodAPIBase         = "https://api.bot.qq.com"
	sandboxAPIBase      = "https://sandbox.api.sgroup.qq.com"
	tokenRefreshMargin  = 5 * time.Minute
	requestTimeout      = 20 * time.Second
	maxBodyBytes        = 1 << 20
	maxUploadImageBytes = 4 << 20
	passiveCacheCap     = 256
	mediaCacheCap       = 128
	maxMediaCacheTTL    = time.Hour
)

var (
	_ channel.Channel = (*Channel)(nil)

	// errStreamTextTooLong 表示流式帧文本超出了 QQ 单条消息字符上限。
	errStreamTextTooLong = errors.New("qq stream message exceeds max rune limit")
	// errStreamPrefixMismatch 表示后续流式帧未保持 QQ 已下发文本前缀。
	errStreamPrefixMismatch = errors.New("qq stream frame does not preserve accepted prefix")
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

// tokenProvider 负责 QQ 机器人的 AppAccessToken 缓存、5 分钟提前续期与无锁 I/O 单飞刷新。
type tokenProvider struct {
	appID        string
	clientSecret string
	httpClient   *http.Client

	mu       sync.Mutex
	tokenVal string
	expiry   time.Time
	inflight chan struct{}
}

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

// invalidate 使过期的访问令牌失效；若传入 staleToken，仅在缓存令牌与之匹配时清空。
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

type cachedMedia struct {
	fileInfo  string
	expiresAt time.Time
}

// Channel 封装单个 QQ 官方机器人的 v2 HTTP API、WebSocket 网关、Markdown 自动探测与被动回复跟踪。
type Channel struct {
	cfg        config.QQConfig
	apiBase    string
	httpClient *http.Client
	tokens     *tokenProvider

	markdownDisabled atomic.Bool

	passiveMu    sync.Mutex
	passiveSlots map[string]*passiveSlot
	passiveOrder []string

	mediaMu    sync.Mutex
	mediaSlots map[string]cachedMedia
	mediaOrder []string
}

// New 基于已校验的 QQConfig 构造单机器人 QQ 通道。
func New(cfg config.QQConfig, httpClient *http.Client) *Channel {
	apiBase := prodAPIBase
	if cfg.Sandbox {
		apiBase = sandboxAPIBase
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &Channel{
		cfg:          cfg,
		apiBase:      apiBase,
		httpClient:   httpClient,
		tokens:       newTokenProvider(cfg.AppID, cfg.ClientSecret, httpClient),
		passiveSlots: make(map[string]*passiveSlot),
		mediaSlots:   make(map[string]cachedMedia),
	}
	if cfg.Markdown == config.QQMarkdownOff {
		c.markdownDisabled.Store(true)
	}
	return c
}

// Name 返回通道名称。
func (c *Channel) Name() string { return "qq" }

// Send 实现 channel.Channel，向 QQ 单聊或群聊发送消息（单聊锚点过期时平滑降级主动推送）。
func (c *Channel) Send(ctx context.Context, target channel.OutboundTarget, text string) error {
	if target.IsGroup {
		groupOpenID := strings.TrimSpace(target.GroupID)
		if groupOpenID == "" {
			groupOpenID = strings.TrimSpace(target.TargetID)
		}
		return c.sendTarget(ctx, true, groupOpenID, text, target.ReplyAnchor)
	}
	return c.sendTarget(ctx, false, strings.TrimSpace(target.TargetID), text, target.ReplyAnchor)
}

// SendImage 实现 channel.Channel，通过 QQ 开放平台 v2 富媒体接口上传并发送内联图片或 GIF 表情包。
func (c *Channel) SendImage(
	ctx context.Context,
	target channel.OutboundTarget,
	_ string,
	data []byte,
) error {
	if len(data) == 0 {
		return errors.New("qq image payload is empty")
	}
	if len(data) > maxUploadImageBytes {
		return fmt.Errorf("qq image payload exceeds %d bytes", maxUploadImageBytes)
	}
	targetOpenID := strings.TrimSpace(target.TargetID)
	if target.IsGroup {
		if gid := strings.TrimSpace(target.GroupID); gid != "" {
			targetOpenID = gid
		}
	}
	if targetOpenID == "" {
		if target.IsGroup {
			return errors.New("qq group_openid is empty")
		}
		return errors.New("qq c2c open_id is empty")
	}

	fileInfo, err := c.uploadImageMedia(ctx, target.IsGroup, targetOpenID, data)
	if err != nil {
		return err
	}

	replyAnchor := strings.TrimSpace(target.ReplyAnchor)
	msgID := ""
	seq := 0
	if replyAnchor != "" {
		if reserved, ok := c.reservePassiveSeq(replyAnchor); ok {
			msgID = replyAnchor
			seq = reserved
		}
	}
	payload := qqMessageRequest{
		MsgType: 7,
		Media:   &qqMedia{FileInfo: fileInfo},
		MsgID:   msgID,
		MsgSeq:  seq,
	}
	if target.IsGroup {
		err = c.postGroupMessage(ctx, targetOpenID, payload)
	} else {
		err = c.postC2CMessage(ctx, targetOpenID, payload)
	}
	if err != nil {
		return err
	}
	slog.Info(
		"qq image sent",
		"group", target.IsGroup,
		"proactive", msgID == "",
		"bytes", len(data),
	)
	return nil
}

func (c *Channel) uploadImageMedia(
	ctx context.Context,
	isGroup bool,
	targetOpenID string,
	data []byte,
) (string, error) {
	sum := sha256.Sum256(data)
	cacheKey := fmt.Sprintf("%t:%s:%x", isGroup, targetOpenID, sum)
	if cached, ok := c.lookupMediaCache(cacheKey); ok {
		return cached, nil
	}

	var endpoint string
	if isGroup {
		endpoint = fmt.Sprintf("%s/v2/groups/%s/files", c.apiBase, url.PathEscape(targetOpenID))
	} else {
		endpoint = fmt.Sprintf("%s/v2/users/%s/files", c.apiBase, url.PathEscape(targetOpenID))
	}
	// 不传 file_name，确保 QQ 客户端按内联图片或动图渲染而非下载卡片。
	body, err := c.doAPI(ctx, http.MethodPost, endpoint, qqUploadFileRequest{
		FileType:   1,
		FileData:   base64.StdEncoding.EncodeToString(data),
		SrvSendMsg: false,
	})
	if err != nil {
		return "", err
	}
	var resp qqUploadFileResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("decode qq media upload response: %w", err)
	}
	fileInfo := strings.TrimSpace(resp.FileInfo)
	if fileInfo == "" {
		return "", errors.New("qq media upload returned empty file_info")
	}
	if resp.TTL > 120 {
		ttl := min(time.Duration(resp.TTL-60)*time.Second, maxMediaCacheTTL)
		c.storeMediaCache(cacheKey, fileInfo, time.Now().Add(ttl))
	}
	return fileInfo, nil
}

func (c *Channel) lookupMediaCache(key string) (string, bool) {
	now := time.Now()
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()
	entry, ok := c.mediaSlots[key]
	if !ok || !now.Before(entry.expiresAt) {
		if ok {
			delete(c.mediaSlots, key)
		}
		return "", false
	}
	return entry.fileInfo, true
}

func (c *Channel) storeMediaCache(key, fileInfo string, expiresAt time.Time) {
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()
	if _, exists := c.mediaSlots[key]; !exists {
		if len(c.mediaOrder) >= mediaCacheCap {
			oldest := c.mediaOrder[0]
			c.mediaOrder = c.mediaOrder[1:]
			delete(c.mediaSlots, oldest)
		}
		c.mediaOrder = append(c.mediaOrder, key)
	}
	c.mediaSlots[key] = cachedMedia{
		fileInfo:  fileInfo,
		expiresAt: expiresAt,
	}
}

// BeginStream 实现 channel.Channel；仅对带有效被动锚点的单聊目标开启 C2C 原生流式输出，群聊返回 nil。
func (c *Channel) BeginStream(_ context.Context, target channel.OutboundTarget) (channel.StreamWriter, error) {
	if target.IsGroup {
		return nil, nil
	}
	return c.beginC2CStream(target.TargetID, target.ReplyAnchor), nil
}

// recordInboundMsg 记录入站消息 ID 的本地接收时间，供被动回复窗口（4m30s / 5 次）校验使用。
func (c *Channel) recordInboundMsg(msgID string, receivedAt time.Time) {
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
func (c *Channel) reservePassiveSeq(msgID string) (int, bool) {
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

func (c *Channel) insertPassiveSlotLocked(msgID string, slot *passiveSlot) {
	if len(c.passiveOrder) >= passiveCacheCap {
		oldest := c.passiveOrder[0]
		c.passiveOrder = c.passiveOrder[1:]
		delete(c.passiveSlots, oldest)
	}
	c.passiveSlots[msgID] = slot
	c.passiveOrder = append(c.passiveOrder, msgID)
}

func (c *Channel) shouldTryMarkdown() bool {
	if c.cfg.Markdown == config.QQMarkdownOff {
		return false
	}
	if c.cfg.Markdown == config.QQMarkdownOn {
		return true
	}
	return !c.markdownDisabled.Load()
}

func (c *Channel) recordMarkdownRejection() {
	if c.cfg.Markdown == config.QQMarkdownAuto {
		if !c.markdownDisabled.Swap(true) {
			slog.Info("qq markdown rejected in auto mode; caching plain text fallback")
		}
	}
}

func (c *Channel) sendTarget(
	ctx context.Context,
	isGroup bool,
	targetOpenID string,
	text string,
	replyAnchor string,
) error {
	if targetOpenID == "" {
		if isGroup {
			return errors.New("qq group_openid is empty")
		}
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
			} else if !proactiveUsed {
				slog.Warn(
					"qq passive anchor expired or exhausted; falling back to proactive send",
					"group", isGroup,
				)
				proactiveUsed = true
			}
		}
		var retrySeq func() (int, bool)
		if msgID != "" {
			retrySeq = func() (int, bool) {
				return c.reservePassiveSeq(msgID)
			}
		}
		if err := c.sendMessageChunk(ctx, isGroup, targetOpenID, chunk, msgID, seq, retrySeq); err != nil {
			return err
		}
	}
	slog.Info(
		"qq message sent",
		"group", isGroup,
		"proactive", proactiveUsed,
		"chunks", len(chunks),
		"chars", utf8.RuneCountInString(text),
	)
	return nil
}

func (c *Channel) beginC2CStream(openID, replyAnchor string) channel.StreamWriter {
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
		ch:          c,
		openID:      openID,
		msgID:       replyAnchor,
		msgSeq:      seq,
		contentType: contentType,
	}
}

type qqMarkdown struct {
	Content string `json:"content"`
}

type qqMedia struct {
	FileInfo string `json:"file_info"`
}

type qqUploadFileRequest struct {
	FileType   int    `json:"file_type"`
	FileData   string `json:"file_data"`
	SrvSendMsg bool   `json:"srv_send_msg"`
}

type qqUploadFileResponse struct {
	FileInfo string `json:"file_info"`
	TTL      int    `json:"ttl"`
}

type qqMessageRequest struct {
	MsgType  int         `json:"msg_type"`
	Content  string      `json:"content,omitempty"`
	Markdown *qqMarkdown `json:"markdown,omitempty"`
	Media    *qqMedia    `json:"media,omitempty"`
	MsgID    string      `json:"msg_id,omitempty"`
	MsgSeq   int         `json:"msg_seq,omitempty"`
}

func (c *Channel) sendMessageChunk(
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

func (c *Channel) postC2CMessage(ctx context.Context, openID string, payload qqMessageRequest) error {
	endpoint := fmt.Sprintf("%s/v2/users/%s/messages", c.apiBase, url.PathEscape(openID))
	_, err := c.doAPI(ctx, http.MethodPost, endpoint, payload)
	return err
}

func (c *Channel) postGroupMessage(ctx context.Context, groupOpenID string, payload qqMessageRequest) error {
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
	ch          *Channel
	openID      string
	msgID       string
	msgSeq      int
	contentType string
	streamMsgID string
	accepted    string
	index       int
}

func (s *c2cStream) Update(ctx context.Context, fullText string) error {
	return s.push(ctx, fullText, 1)
}

func (s *c2cStream) Finish(ctx context.Context, finalText string) error {
	return s.push(ctx, finalText, 10)
}

func (s *c2cStream) push(ctx context.Context, text string, inputState int) error {
	if s.index > 0 {
		if strings.HasPrefix(s.accepted, text) {
			if inputState != 10 {
				return nil
			}
			text = s.accepted
		} else if !strings.HasPrefix(text, s.accepted) {
			if inputState != 10 {
				return errStreamPrefixMismatch
			}
			if _, sealErr := s.postFrame(ctx, s.accepted, 10); sealErr != nil {
				slog.Warn("qq c2c stream seal on prefix mismatch failed", "error", sealErr)
			} else {
				s.index++
			}
			return s.ch.sendTarget(ctx, false, s.openID, text, s.msgID)
		}
	}
	if utf8.RuneCountInString(text) > MaxMessageRunes {
		return errStreamTextTooLong
	}
	body, err := s.postFrame(ctx, text, inputState)
	if err != nil && s.index == 0 && s.contentType == "markdown" && ctx.Err() == nil && isAPIRejection(err) {
		s.ch.recordMarkdownRejection()
		slog.Warn("qq c2c stream frame 0 rejected markdown; retrying with text", "error", err)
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
	s.accepted = text
	if inputState == 10 {
		slog.Info(
			"qq c2c stream finished",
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
	endpoint := fmt.Sprintf("%s/v2/users/%s/stream_messages", s.ch.apiBase, url.PathEscape(s.openID))
	return s.ch.doAPI(ctx, http.MethodPost, endpoint, payload)
}

func (c *Channel) doAPI(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	body, status, usedToken, err := c.doAPIOnce(ctx, method, endpoint, payload)
	if status == http.StatusUnauthorized {
		c.tokens.invalidate(usedToken)
		body, _, _, err = c.doAPIOnce(ctx, method, endpoint, payload)
	}
	return body, err
}

func (c *Channel) doAPIOnce(ctx context.Context, method, endpoint string, payload any) ([]byte, int, string, error) {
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
