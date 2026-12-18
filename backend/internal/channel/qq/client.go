// Package qq 实现腾讯 QQ 开放平台官方机器人 v2 协议（Token 缓存、WebSocket 长连接、C2C 原生流式与主动单聊）。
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
	"time"

	"praxis/internal/channel"
)

const (
	tokenEndpoint      = "https://bots.qq.com/app/getAppAccessToken"
	prodAPIBase        = "https://api.bot.qq.com"
	sandboxAPIBase     = "https://sandbox.api.sgroup.qq.com"
	targetGroupPrefix  = "group:"
	tokenRefreshMargin = 5 * time.Minute
	qqRequestTimeout   = 20 * time.Second
	qqMaxBodyBytes     = 1 << 20
	qqMaxMessageRunes  = 1800
	qqMsgSeqCacheCap   = 256
)

// Config 定义 QQ 官方机器人接入凭据与单聊发送策略。
type Config struct {
	AppID        string
	ClientSecret string
	Stream       bool
	Markdown     bool
	Sandbox      bool
}

// Channel 实现面向 QQ 开放平台单聊（C2C）的 channel.Channel。
type Channel struct {
	cfg        Config
	apiBase    string
	httpClient *http.Client

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time

	seqMu    sync.Mutex
	msgSeqs  map[string]int
	seqOrder []string
}

// New 构造 QQ 官方机器人通道实例；httpClient 复用全局代理与连接池配置。
func New(cfg Config, httpClient *http.Client) *Channel {
	apiBase := prodAPIBase
	if cfg.Sandbox {
		apiBase = sandboxAPIBase
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Channel{
		cfg:        cfg,
		apiBase:    apiBase,
		httpClient: httpClient,
		msgSeqs:    make(map[string]int),
	}
}

func (c *Channel) Name() string { return "qq" }

// Send 向指定单聊 user_openid 或群聊 group:<group_openid> 发送消息；replyAnchor 为空时走主动推送，超长文本自动分段。
func (c *Channel) Send(ctx context.Context, targetID, text, replyAnchor string) error {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return errors.New("qq target id is empty")
	}
	groupID, isGroup := strings.CutPrefix(targetID, targetGroupPrefix)
	chunks := channel.SplitChunks(text, qqMaxMessageRunes)
	for _, chunk := range chunks {
		if err := c.sendChunk(ctx, targetID, groupID, isGroup, chunk, replyAnchor); err != nil {
			return err
		}
	}
	slog.Info("qq message sent", "group", isGroup, "proactive", replyAnchor == "", "chunks", len(chunks), "chars", len([]rune(text)))
	return nil
}

// BeginStream 为带被动回复锚点的单聊消息开启 C2C 原生流式输出句柄；群聊、关闭流式或主动推送时返回 nil 交由兜底发送。
func (c *Channel) BeginStream(_ context.Context, targetID, replyAnchor string) (channel.StreamWriter, error) {
	if !c.cfg.Stream || strings.TrimSpace(replyAnchor) == "" || strings.HasPrefix(strings.TrimSpace(targetID), targetGroupPrefix) {
		return nil, nil
	}
	return &c2cStream{
		ch:     c,
		openID: strings.TrimSpace(targetID),
		msgID:  strings.TrimSpace(replyAnchor),
		msgSeq: c.nextMsgSeq(replyAnchor),
	}, nil
}

func (c *Channel) sendChunk(ctx context.Context, targetID, groupID string, isGroup bool, text, replyAnchor string) error {
	seq := 0
	if replyAnchor != "" {
		seq = c.nextMsgSeq(replyAnchor)
	}
	post := func(payload c2cMessageRequest) error {
		if isGroup {
			return c.postGroupMessage(ctx, groupID, payload)
		}
		return c.postC2CMessage(ctx, targetID, payload)
	}
	if c.cfg.Markdown {
		if err := post(c2cMessageRequest{
			MsgType:  2,
			Markdown: &c2cMarkdown{Content: text},
			MsgID:    replyAnchor,
			MsgSeq:   seq,
		}); err == nil {
			return nil
		} else {
			// 未开通或平台拒绝 Markdown 渲染时自动降级纯文本重试，避免丢消息。
			slog.Warn("qq markdown send failed; falling back to plain text", "group", isGroup, "error", err)
			if replyAnchor != "" {
				seq = c.nextMsgSeq(replyAnchor)
			}
		}
	}
	return post(c2cMessageRequest{
		MsgType: 0,
		Content: text,
		MsgID:   replyAnchor,
		MsgSeq:  seq,
	})
}

type c2cMarkdown struct {
	Content string `json:"content"`
}

type c2cMessageRequest struct {
	MsgType  int          `json:"msg_type"`
	Content  string       `json:"content,omitempty"`
	Markdown *c2cMarkdown `json:"markdown,omitempty"`
	MsgID    string       `json:"msg_id,omitempty"`
	MsgSeq   int          `json:"msg_seq,omitempty"`
}

func (c *Channel) postC2CMessage(ctx context.Context, openID string, payload c2cMessageRequest) error {
	endpoint := fmt.Sprintf("%s/v2/users/%s/messages", c.apiBase, url.PathEscape(openID))
	_, err := c.doAPI(ctx, http.MethodPost, endpoint, payload)
	return err
}

func (c *Channel) postGroupMessage(ctx context.Context, groupOpenID string, payload c2cMessageRequest) error {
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
	contentType := "markdown"
	if !s.ch.cfg.Markdown {
		contentType = "text"
	}
	payload := c2cStreamRequest{
		InputMode:   "replace",
		InputState:  inputState,
		ContentType: contentType,
		ContentRaw:  text,
		MsgID:       s.msgID,
		StreamMsgID: s.streamMsgID,
		MsgSeq:      s.msgSeq,
		Index:       s.index,
	}
	endpoint := fmt.Sprintf("%s/v2/users/%s/stream_messages", s.ch.apiBase, url.PathEscape(s.openID))
	body, err := s.ch.doAPI(ctx, http.MethodPost, endpoint, payload)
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
		slog.Info("qq stream finished", "chunks", s.index+1, "chars", len([]rune(text)))
	}
	s.index++
	return nil
}

func (c *Channel) nextMsgSeq(msgID string) int {
	c.seqMu.Lock()
	defer c.seqMu.Unlock()
	if seq, ok := c.msgSeqs[msgID]; ok {
		seq++
		c.msgSeqs[msgID] = seq
		return seq
	}
	if len(c.seqOrder) >= qqMsgSeqCacheCap {
		oldest := c.seqOrder[0]
		c.seqOrder = c.seqOrder[1:]
		delete(c.msgSeqs, oldest)
	}
	c.msgSeqs[msgID] = 1
	c.seqOrder = append(c.seqOrder, msgID)
	return 1
}

// getAccessToken 返回未过期的缓存凭据，到期前 5 分钟自动单飞刷新。
func (c *Channel) getAccessToken(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	if c.accessToken != "" && time.Now().Add(tokenRefreshMargin).Before(c.tokenExpiry) {
		return c.accessToken, nil
	}

	reqBody, err := json.Marshal(struct {
		AppID        string `json:"appId"`
		ClientSecret string `json:"clientSecret"`
	}{
		AppID:        c.cfg.AppID,
		ClientSecret: c.cfg.ClientSecret,
	})
	if err != nil {
		return "", fmt.Errorf("encode qq token request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, qqRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, tokenEndpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("build qq token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("request qq access token: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, qqMaxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read qq token response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("qq token endpoint returned HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode qq token response: %w", err)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", errors.New("qq token endpoint returned empty access_token")
	}
	ttl := parseFlexibleSeconds(parsed.ExpiresIn, 7200)
	c.accessToken = parsed.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(ttl) * time.Second)
	return c.accessToken, nil
}

func (c *Channel) invalidateToken() {
	c.tokenMu.Lock()
	c.accessToken = ""
	c.tokenExpiry = time.Time{}
	c.tokenMu.Unlock()
}

func (c *Channel) doAPI(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	body, status, err := c.doAPIOnce(ctx, method, endpoint, payload)
	if status == http.StatusUnauthorized {
		c.invalidateToken()
		body, _, err = c.doAPIOnce(ctx, method, endpoint, payload)
	}
	return body, err
}

func (c *Channel) doAPIOnce(ctx context.Context, method, endpoint string, payload any) ([]byte, int, error) {
	token, err := c.getAccessToken(ctx)
	if err != nil {
		return nil, 0, err
	}
	var reader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("encode qq api payload: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	reqCtx, cancel := context.WithTimeout(ctx, qqRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, reader)
	if err != nil {
		return nil, 0, fmt.Errorf("build qq api request: %w", err)
	}
	req.Header.Set("Authorization", "QQBot "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("call qq api: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, qqMaxBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read qq api response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var apiErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(respBody, &apiErr) == nil && (apiErr.Code != 0 || apiErr.Message != "") {
			return respBody, resp.StatusCode, fmt.Errorf("qq api HTTP %d (code %d): %s", resp.StatusCode, apiErr.Code, apiErr.Message)
		}
		return respBody, resp.StatusCode, fmt.Errorf("qq api returned HTTP %d", resp.StatusCode)
	}
	return respBody, resp.StatusCode, nil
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
