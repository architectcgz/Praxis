// Package telegram 基于纯标准库 net/http 实现 Telegram Bot API 长轮询入站与私聊/群聊编辑式流式出站通道。
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"praxis/internal/channel"
	"praxis/internal/config"
)

const (
	// MaxMessageRunes 是 Telegram 单条文本或流式编辑气泡的安全字符上限。
	MaxMessageRunes = 4000

	defaultAPIBaseURL    = "https://api.telegram.org"
	requestTimeout       = 20 * time.Second
	typingActionTimeout  = 3 * time.Second
	pollTimeoutSeconds   = 30
	pollHTTPTimeout      = 45 * time.Second
	maxBodyBytes         = 4 << 20
	maxRateLimitRetries  = 3
	defaultRateLimitWait = 1 * time.Second
)

var (
	_ channel.Channel = (*Channel)(nil)

	errStreamTextTooLong = errors.New("telegram stream message exceeds max rune limit")
)

type apiError struct {
	statusCode  int
	errorCode   int
	description string
	retryAfter  time.Duration
}

func (e *apiError) Error() string {
	if e.description != "" {
		return fmt.Sprintf("telegram api HTTP %d (code %d): %s", e.statusCode, e.errorCode, e.description)
	}
	return fmt.Sprintf("telegram api returned HTTP %d", e.statusCode)
}

func (e *apiError) isRateLimited() bool {
	return e.statusCode == http.StatusTooManyRequests || e.errorCode == http.StatusTooManyRequests
}

func (e *apiError) isNotModified() bool {
	return strings.Contains(strings.ToLower(e.description), "message is not modified")
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

type botIdentity struct {
	id       int64
	username string
}

// Channel 封装单个 Telegram Bot 的身份发现、长轮询入站、分段发送与私聊/群聊流式气泡编辑能力。
type Channel struct {
	cfg        config.TelegramConfig
	apiBase    string
	httpClient *http.Client

	idMu sync.RWMutex
	self botIdentity
}

// New 基于已校验的 TelegramConfig 构造单机器人 Telegram 通道。
func New(cfg config.TelegramConfig, httpClient *http.Client) *Channel {
	apiBase := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = defaultAPIBaseURL
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Channel{
		cfg:        cfg,
		apiBase:    apiBase,
		httpClient: httpClient,
	}
}

// Name 返回通道名称。
func (c *Channel) Name() string { return "telegram" }

// BotUsername 返回经 getMe 发现并小写的机器人用户名（不含前导 @）；未就绪时返回空串。
func (c *Channel) BotUsername() string {
	c.idMu.RLock()
	username := c.self.username
	c.idMu.RUnlock()
	return username
}

func (c *Channel) setIdentity(id botIdentity) {
	c.idMu.Lock()
	c.self = id
	c.idMu.Unlock()
}

// Send 实现 channel.Channel，将长文本按 MaxMessageRunes 分段发送并在首段挂载回复锚点。
func (c *Channel) Send(ctx context.Context, target channel.OutboundTarget, text string) error {
	chatID := resolveChatID(target)
	if chatID == "" {
		return errors.New("telegram chat_id is empty")
	}
	chunks := channel.SplitChunks(text, MaxMessageRunes)
	if len(chunks) == 0 {
		return nil
	}
	replyToID := parseReplyMessageID(target.ReplyAnchor)
	for i, chunk := range chunks {
		anchor := int64(0)
		if i == 0 {
			anchor = replyToID
		}
		if _, err := c.sendMessageChunk(ctx, chatID, chunk, anchor); err != nil {
			return err
		}
	}
	slog.Info(
		"telegram message sent",
		"group", target.IsGroup,
		"chunks", len(chunks),
		"chars", utf8.RuneCountInString(text),
	)
	return nil
}

// SendImage 实现 channel.Channel，向 Telegram 私聊或群聊发送静态图片或 GIF 动图表情包。
func (c *Channel) SendImage(
	ctx context.Context,
	target channel.OutboundTarget,
	fileName string,
	data []byte,
) error {
	chatID := resolveChatID(target)
	if chatID == "" {
		return errors.New("telegram chat_id is empty")
	}
	if len(data) == 0 {
		return errors.New("telegram image payload is empty")
	}
	name := strings.TrimSpace(fileName)
	if name == "" {
		name = "sticker.png"
	}
	method := "sendPhoto"
	fieldName := "photo"
	if strings.EqualFold(filepath.Ext(name), ".gif") {
		method = "sendAnimation"
		fieldName = "animation"
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("chat_id", chatID); err != nil {
		return fmt.Errorf("write telegram chat_id field: %w", err)
	}
	if replyToID := parseReplyMessageID(target.ReplyAnchor); replyToID > 0 {
		encoded, err := json.Marshal(replyParameters{
			MessageID:                replyToID,
			AllowSendingWithoutReply: true,
		})
		if err != nil {
			return fmt.Errorf("encode telegram reply_parameters: %w", err)
		}
		if err := writer.WriteField("reply_parameters", string(encoded)); err != nil {
			return fmt.Errorf("write telegram reply_parameters field: %w", err)
		}
	}
	part, err := writer.CreateFormFile(fieldName, name)
	if err != nil {
		return fmt.Errorf("create telegram %s form part: %w", fieldName, err)
	}
	if _, err := part.Write(data); err != nil {
		return fmt.Errorf("write telegram %s payload: %w", fieldName, err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("close telegram multipart body: %w", err)
	}

	if _, err := c.callRawWithRetry(ctx, method, writer.FormDataContentType(), buf.Bytes()); err != nil {
		return err
	}
	slog.Info(
		"telegram image sent",
		"group", target.IsGroup,
		"method", method,
		"bytes", len(data),
	)
	return nil
}

// DownloadFile 通过 Telegram getFile 接口按 file_id 安全下载入站图片或表情包字节（上限 maxBytes）。
func (c *Channel) DownloadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, error) {
	trimmed := strings.TrimSpace(fileID)
	if trimmed == "" {
		return nil, errors.New("telegram file_id is empty")
	}
	raw, err := c.callAPIWithRetry(ctx, "getFile", map[string]string{"file_id": trimmed})
	if err != nil {
		return nil, err
	}
	var meta struct {
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("decode telegram getFile result: %w", err)
	}
	filePath := strings.TrimLeft(strings.TrimSpace(meta.FilePath), "/")
	if filePath == "" {
		return nil, errors.New("telegram getFile returned empty file_path")
	}

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	endpoint := c.apiBase + "/file/bot" + c.cfg.BotToken + "/" + filePath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build telegram file download request: %w", unwrapNetErr(err))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download telegram file: %w", unwrapNetErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("telegram file download returned HTTP %d", resp.StatusCode)
	}
	if maxBytes <= 0 {
		maxBytes = maxBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read telegram file body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("telegram file exceeds %d bytes", maxBytes)
	}
	return data, nil
}

// BeginStream 实现 channel.Channel，在私聊与群聊中均通过 sendMessage + editMessageText 提供实时流式气泡。
func (c *Channel) BeginStream(ctx context.Context, target channel.OutboundTarget) (channel.StreamWriter, error) {
	if !c.cfg.Stream {
		return nil, nil
	}
	chatID := resolveChatID(target)
	if chatID == "" {
		return nil, errors.New("telegram chat_id is empty")
	}
	c.sendTypingBestEffort(ctx, chatID)
	return &telegramStream{
		ch:        c,
		chatID:    chatID,
		replyToID: parseReplyMessageID(target.ReplyAnchor),
	}, nil
}

type replyParameters struct {
	MessageID                int64 `json:"message_id"`
	AllowSendingWithoutReply bool  `json:"allow_sending_without_reply"`
}

type linkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type sendMessageRequest struct {
	ChatID             string              `json:"chat_id"`
	Text               string              `json:"text"`
	ReplyParameters    *replyParameters    `json:"reply_parameters,omitempty"`
	LinkPreviewOptions *linkPreviewOptions `json:"link_preview_options,omitempty"`
}

type editMessageTextRequest struct {
	ChatID             string              `json:"chat_id"`
	MessageID          int64               `json:"message_id"`
	Text               string              `json:"text"`
	LinkPreviewOptions *linkPreviewOptions `json:"link_preview_options,omitempty"`
}

type sendChatActionRequest struct {
	ChatID string `json:"chat_id"`
	Action string `json:"action"`
}

type sentMessageResult struct {
	MessageID int64 `json:"message_id"`
}

type telegramStream struct {
	ch        *Channel
	chatID    string
	replyToID int64
	messageID int64
	lastText  string
}

func (s *telegramStream) Update(ctx context.Context, fullText string) error {
	text := strings.TrimSpace(fullText)
	if text == "" {
		return nil
	}
	if utf8.RuneCountInString(text) > MaxMessageRunes {
		return errStreamTextTooLong
	}
	if s.messageID != 0 && text == s.lastText {
		return nil
	}
	if s.messageID == 0 {
		msgID, err := s.ch.sendMessageChunk(ctx, s.chatID, text, s.replyToID)
		if err != nil {
			return err
		}
		s.messageID = msgID
		s.lastText = text
		return nil
	}
	if err := s.ch.editMessageChunk(ctx, s.chatID, s.messageID, text); err != nil {
		return err
	}
	s.lastText = text
	return nil
}

func (s *telegramStream) Finish(ctx context.Context, finalText string) error {
	chunks := channel.SplitChunks(finalText, MaxMessageRunes)
	if len(chunks) == 0 {
		return nil
	}
	first := chunks[0]
	if s.messageID == 0 {
		msgID, err := s.ch.sendMessageChunk(ctx, s.chatID, first, s.replyToID)
		if err != nil {
			return err
		}
		s.messageID = msgID
		s.lastText = first
	} else if first != s.lastText {
		if err := s.ch.editMessageChunk(ctx, s.chatID, s.messageID, first); err != nil {
			return err
		}
		s.lastText = first
	}
	for _, chunk := range chunks[1:] {
		if _, err := s.ch.sendMessageChunk(ctx, s.chatID, chunk, 0); err != nil {
			return err
		}
	}
	return nil
}

func (c *Channel) sendTypingBestEffort(ctx context.Context, chatID string) {
	if ctx.Err() != nil {
		return
	}
	_, err := c.callAPI(ctx, "sendChatAction", typingActionTimeout, sendChatActionRequest{
		ChatID: chatID,
		Action: "typing",
	})
	if err != nil && ctx.Err() == nil {
		slog.Debug("telegram sendChatAction failed", "error", err)
	}
}

func (c *Channel) sendMessageChunk(
	ctx context.Context,
	chatID string,
	text string,
	replyToID int64,
) (int64, error) {
	req := sendMessageRequest{
		ChatID: chatID,
		Text:   text,
		LinkPreviewOptions: &linkPreviewOptions{
			IsDisabled: true,
		},
	}
	if replyToID > 0 {
		req.ReplyParameters = &replyParameters{
			MessageID:                replyToID,
			AllowSendingWithoutReply: true,
		}
	}
	raw, err := c.callAPIWithRetry(ctx, "sendMessage", req)
	if err != nil {
		return 0, err
	}
	var sent sentMessageResult
	if err := json.Unmarshal(raw, &sent); err != nil {
		return 0, fmt.Errorf("decode telegram sendMessage result: %w", err)
	}
	return sent.MessageID, nil
}

func (c *Channel) editMessageChunk(ctx context.Context, chatID string, messageID int64, text string) error {
	req := editMessageTextRequest{
		ChatID:    chatID,
		MessageID: messageID,
		Text:      text,
		LinkPreviewOptions: &linkPreviewOptions{
			IsDisabled: true,
		},
	}
	_, err := c.callAPIWithRetry(ctx, "editMessageText", req)
	if err != nil {
		if apiErr, ok := errors.AsType[*apiError](err); ok && apiErr.isNotModified() {
			return nil
		}
		return err
	}
	return nil
}

func (c *Channel) callAPIWithRetry(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	var (
		contentType string
		rawBody     []byte
	)
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode telegram %s payload: %w", method, err)
		}
		contentType = "application/json"
		rawBody = encoded
	}
	return c.callRawWithRetry(ctx, method, contentType, rawBody)
}

func (c *Channel) callRawWithRetry(
	ctx context.Context,
	method string,
	contentType string,
	rawBody []byte,
) (json.RawMessage, error) {
	for attempt := 0; ; attempt++ {
		raw, err := c.callRawAPI(ctx, method, requestTimeout, contentType, rawBody)
		if err == nil {
			return raw, nil
		}
		apiErr, ok := errors.AsType[*apiError](err)
		if !ok || !apiErr.isRateLimited() || attempt >= maxRateLimitRetries {
			return nil, err
		}
		wait := apiErr.retryAfter
		if wait <= 0 {
			wait = defaultRateLimitWait
		}
		slog.Warn(
			"telegram api rate limited; waiting before retry",
			"method", method,
			"retryAfter", wait,
			"attempt", attempt+1,
		)
		if err := sleepWithContext(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *Channel) callAPI(
	ctx context.Context,
	method string,
	timeout time.Duration,
	payload any,
) (json.RawMessage, error) {
	var (
		contentType string
		rawBody     []byte
	)
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode telegram %s payload: %w", method, err)
		}
		contentType = "application/json"
		rawBody = encoded
	}
	return c.callRawAPI(ctx, method, timeout, contentType, rawBody)
}

func (c *Channel) callRawAPI(
	ctx context.Context,
	method string,
	timeout time.Duration,
	contentType string,
	rawBody []byte,
) (json.RawMessage, error) {
	var bodyReader io.Reader
	if len(rawBody) > 0 {
		bodyReader = bytes.NewReader(rawBody)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := c.apiBase + "/bot" + c.cfg.BotToken + "/" + method
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build telegram %s request: %w", method, unwrapNetErr(err))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call telegram %s: %w", method, unwrapNetErr(err))
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read telegram %s response: %w", method, err)
	}

	var envelope apiResponse
	decodeErr := json.Unmarshal(respBody, &envelope)
	httpFailed := resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices
	if httpFailed || decodeErr != nil || !envelope.OK {
		apiErr := &apiError{
			statusCode:  resp.StatusCode,
			errorCode:   envelope.ErrorCode,
			description: strings.TrimSpace(envelope.Description),
		}
		if envelope.Parameters != nil && envelope.Parameters.RetryAfter > 0 {
			apiErr.retryAfter = time.Duration(envelope.Parameters.RetryAfter) * time.Second
		}
		if decodeErr != nil && !httpFailed {
			return nil, fmt.Errorf("decode telegram %s response: %w", method, decodeErr)
		}
		return nil, apiErr
	}
	return envelope.Result, nil
}

func resolveChatID(target channel.OutboundTarget) string {
	if target.IsGroup {
		if id := strings.TrimSpace(target.GroupID); id != "" {
			return id
		}
	}
	return strings.TrimSpace(target.TargetID)
}

func parseReplyMessageID(anchor string) int64 {
	trimmed := strings.TrimSpace(anchor)
	if trimmed == "" {
		return 0
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// unwrapNetErr 剥离可能包含 Bot Token URL 的 *url.Error，防止凭据泄露至日志或错误文本。
func unwrapNetErr(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr != nil && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
