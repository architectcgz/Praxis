package provider

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/ssestream"

	"praxis/core"
)

const (
	// MaxResponseBodyBytes 限制单次非流式模型 HTTP 响应体最大读取字节数（8 MiB）。
	MaxResponseBodyBytes = 8 << 20
	// MaxRetryAfterDelay 钳位上游 Retry-After 响应头建议等待上限（60 秒）。
	MaxRetryAfterDelay = 60 * time.Second

	connectTimeout        = 10 * time.Second
	connectionKeepAlive   = 30 * time.Second
	idleConnectionTimeout = 90 * time.Second
	responseHeaderTimeout = time.Minute
	streamIdleTimeout     = time.Minute
	maxErrorBodyBytes     = 16 << 10
	streamBufferCapacity  = 16
)

var (
	errStreamIdleTimeout    = errors.New("provider response stream idle timeout")
	errResponseBodyTooLarge = errors.New("provider response body exceeds 8 MiB limit")
)

// ProxyMode 标识上游模型与外网工具的网络代理策略。
type ProxyMode string

const (
	ProxyModeEnvironment ProxyMode = "environment"
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeExplicit    ProxyMode = "explicit"
)

// Proxy 保存网络请求使用的代理模式与可选显式代理地址。
type Proxy struct {
	Mode ProxyMode
	URL  *url.URL
}

// NewHTTPTransport 按代理策略构造可跨 provider、mcp 与联网工具复用的标准 *http.Transport。
func NewHTTPTransport(proxy Proxy) *http.Transport {
	dialer := net.Dialer{
		Timeout:   connectTimeout,
		KeepAlive: connectionKeepAlive,
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       idleConnectionTimeout,
		TLSHandshakeTimeout:   connectTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	switch proxy.Mode {
	case ProxyModeDirect:
		transport.Proxy = nil
	case ProxyModeExplicit:
		if proxy.URL != nil {
			transport.Proxy = http.ProxyURL(proxy.URL)
		}
	default:
		transport.Proxy = http.ProxyFromEnvironment
	}
	return transport
}

// HTTPClient 持有共享底层连接池的标准与流式 HTTP 客户端，并发安全且无请求态可变字段。
type HTTPClient struct {
	transport *http.Transport
	standard  *http.Client
	stream    *http.Client
}

// NewHTTPClient 按全局代理策略构造模型 HTTP 客户端：
// Standard 强制 8 MiB 响应体上限；StreamClient 强制 1 分钟单次读空闲超时。
func NewHTTPClient(proxy Proxy) *HTTPClient {
	transport := NewHTTPTransport(proxy)
	return &HTTPClient{
		transport: transport,
		standard: &http.Client{
			Transport: cappedTransport{
				base:     transport,
				maxBytes: MaxResponseBodyBytes,
			},
		},
		stream: &http.Client{
			Transport: streamTransport{
				transport:   transport,
				idleTimeout: streamIdleTimeout,
			},
		},
	}
}

// Standard 返回带 8 MiB 响应体上限保护的标准 *http.Client。
func (c *HTTPClient) Standard() *http.Client {
	return c.standard
}

// StreamClient 返回带 1 分钟单次 Read 空闲超时保护的流式 *http.Client。
func (c *HTTPClient) StreamClient() *http.Client {
	return c.stream
}

// CloseIdleConnections 释放共享传输层上的全部空闲连接。
func (c *HTTPClient) CloseIdleConnections() {
	if c == nil || c.transport == nil {
		return
	}
	c.transport.CloseIdleConnections()
}

type cappedTransport struct {
	base     http.RoundTripper
	maxBytes int64
}

func (t cappedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedReadCloser{
		rc:        resp.Body,
		remaining: t.maxBytes,
	}
	return resp, nil
}

type limitedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
	exceeded  bool
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if l.exceeded {
		return 0, errResponseBodyTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	if l.remaining <= 0 {
		var probe [1]byte
		n, err := l.rc.Read(probe[:])
		if n > 0 {
			l.exceeded = true
			return 0, errResponseBodyTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.rc.Read(p)
	l.remaining -= int64(n)
	return n, err
}

func (l *limitedReadCloser) Close() error {
	return l.rc.Close()
}

type streamTransport struct {
	transport   *http.Transport
	idleTimeout time.Duration
}

func (t streamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	parent := req.Context()
	ctx, cancel := context.WithCancel(parent)
	resp, err := t.transport.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &idleBody{
		ReadCloser: resp.Body,
		parent:     parent,
		timeout:    t.idleTimeout,
		cancel:     cancel,
	}
	return resp, nil
}

type idleBody struct {
	io.ReadCloser
	parent   context.Context
	timeout  time.Duration
	cancel   context.CancelFunc
	timedOut atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	timer := time.AfterFunc(b.timeout, func() {
		b.timedOut.Store(true)
		b.cancel()
	})
	n, err := b.ReadCloser.Read(p)
	timer.Stop()
	if parentErr := b.parent.Err(); err != nil && parentErr != nil && !errors.Is(err, parentErr) {
		return n, fmt.Errorf("provider response read interrupted: %w (cause: %v)", parentErr, err)
	}
	if err != nil && !errors.Is(err, io.EOF) && b.timedOut.Load() && b.parent.Err() == nil {
		return n, fmt.Errorf("provider response stream idle for %s: %w", b.timeout, errStreamIdleTimeout)
	}
	return n, err
}

func (b *idleBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// EmitFunc 向有界流事件通道投递单条协议中立事件。
type EmitFunc func(StreamEvent) error

// StartStream 启动单协程驱动底层流读取并输出有界 StreamEvent；取消或结束时立即关闭底层流与通道。
func StartStream(
	ctx context.Context,
	closer io.Closer,
	run func(EmitFunc) (StopReason, error),
) <-chan StreamEvent {
	events := make(chan StreamEvent, streamBufferCapacity)
	closeStream := sync.OnceFunc(func() {
		_ = closer.Close()
	})
	go func() {
		defer close(events)
		defer closeStream()
		stopClose := context.AfterFunc(ctx, closeStream)
		defer stopClose()

		emit := func(event StreamEvent) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case events <- event:
				return nil
			}
		}

		stopReason, err := run(emit)
		closeStream()
		if ctxErr := ctx.Err(); ctxErr != nil {
			select {
			case events <- StreamEvent{
				Kind: StreamError,
				Err:  ctxErr,
			}:
			default:
			}
			return
		}
		if err != nil {
			select {
			case <-ctx.Done():
			case events <- StreamEvent{
				Kind: StreamError,
				Err:  err,
			}:
			}
			return
		}
		select {
		case <-ctx.Done():
		case events <- StreamEvent{
			Kind:       StreamComplete,
			StopReason: stopReason,
		}:
		}
	}()
	return events
}

type retryMetaError struct {
	retryable  bool
	retryAfter time.Duration
	cause      error
}

func (e retryMetaError) Error() string { return e.cause.Error() }

func (e retryMetaError) Unwrap() error { return e.cause }

// IsRetryable 判断错误是否可由上层模型调用器退避重试；外层取消与超时一律不可重试。
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, core.ErrCancelled) {
		return false
	}
	meta, ok := errors.AsType[retryMetaError](err)
	return ok && meta.retryable
}

// RetryAfterOf 提取上游响应头建议的重试等待时长（已钳位至 <= 60s），无建议时返回 0。
func RetryAfterOf(err error) time.Duration {
	if err == nil {
		return 0
	}
	meta, ok := errors.AsType[retryMetaError](err)
	if !ok || meta.retryAfter <= 0 {
		return 0
	}
	return min(meta.retryAfter, MaxRetryAfterDelay)
}

// ParseRetryAfter 解析 HTTP Retry-After 响应头（支持秒数或 HTTP 日期），结果钳位至 [0, 60s]。
func ParseRetryAfter(header http.Header) time.Duration {
	if header == nil {
		return 0
	}
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
			return 0
		}
		delay := time.Duration(seconds * float64(time.Second))
		return min(delay, MaxRetryAfterDelay)
	}
	if ts, err := http.ParseTime(raw); err == nil {
		delay := time.Until(ts)
		if delay <= 0 {
			return 0
		}
		return min(delay, MaxRetryAfterDelay)
	}
	return 0
}

// IsRetryableHTTPStatus 判断 HTTP 非 2xx 状态码是否属于瞬态可重试故障（408 / 429 / 5xx）。
func IsRetryableHTTPStatus(statusCode int) bool {
	return statusCode == http.StatusRequestTimeout ||
		statusCode == http.StatusTooManyRequests ||
		(statusCode >= http.StatusInternalServerError && statusCode <= 599)
}

// IsRetryableErrorCode 判断上游结构化错误码或错误类型是否属于可重试瞬态故障。
func IsRetryableErrorCode(code string) bool {
	switch strings.ToLower(code) {
	case "server_error", "rate_limit_exceeded", "too_many_requests", "service_unavailable",
		"timeout", "overloaded", "internal_error",
		"rate_limit_error", "overloaded_error", "timeout_error", "api_error":
		return true
	default:
		return false
	}
}

// ContractError 构造不可重试的模型协议契约违背错误（core.ErrUpstream）。
func ContractError(cause error) error {
	return core.NewError(
		core.ErrUpstream,
		"模型返回的数据不符合协议约定，请稍后重试或检查模型配置。",
		cause,
	)
}

// UpstreamError 构造上游模型服务错误（core.ErrUpstream），按需携带可重试标记与 Retry-After 时长。
func UpstreamError(retryable bool, retryAfter time.Duration, cause error) error {
	inner := cause
	if retryable {
		inner = retryMetaError{
			retryable:  true,
			retryAfter: min(max(retryAfter, 0), MaxRetryAfterDelay),
			cause:      cause,
		}
	}
	msg := "上游模型服务请求失败，请检查配置或稍后重试。"
	if retryable {
		msg = "上游模型服务暂时繁忙或不可用，请稍后重试。"
	}
	return core.NewError(core.ErrUpstream, msg, inner)
}

// TimeoutError 构造上游响应或流式空闲超时错误（core.ErrTimeout）。
func TimeoutError(retryable bool, cause error) error {
	inner := cause
	if retryable {
		inner = retryMetaError{
			retryable: true,
			cause:     cause,
		}
	}
	return core.NewError(core.ErrTimeout, "上游模型服务响应超时，请稍后重试。", inner)
}

// ClassifyNonAPIError 基于 Go 类型断言分类非 HTTP API 错误：
// 确定性 URL/TLS/JSON/体积超限错误不可重试，真实网络断连与流空闲超时标记可重试。
func ClassifyNonAPIError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errStreamIdleTimeout) {
		return TimeoutError(true, isolateTransportContextErr(err))
	}
	if errors.Is(err, errResponseBodyTooLarge) {
		return ContractError(err)
	}
	if errors.Is(err, bufio.ErrTooLong) {
		return ContractError(err)
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return ContractError(err)
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return ContractError(err)
	}
	if _, ok := errors.AsType[*json.InvalidUnmarshalError](err); ok {
		return ContractError(err)
	}
	if isDeterministicTLSError(err) {
		return UpstreamError(false, 0, err)
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return classifyURLError(urlErr)
	}
	if netErr, ok := errors.AsType[net.Error](err); ok {
		if netErr.Timeout() {
			return TimeoutError(true, isolateTransportContextErr(err))
		}
		return UpstreamError(true, 0, isolateTransportContextErr(err))
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return UpstreamError(true, 0, err)
	}
	return ContractError(err)
}

func classifyURLError(urlErr *url.Error) error {
	if urlErr == nil {
		return ContractError(errors.New("nil url error"))
	}
	inner := urlErr.Err
	if isDeterministicTLSError(inner) {
		return UpstreamError(false, 0, urlErr)
	}
	if _, ok := errors.AsType[*net.AddrError](inner); ok {
		return UpstreamError(false, 0, urlErr)
	}
	if _, ok := errors.AsType[url.InvalidHostError](inner); ok {
		return UpstreamError(false, 0, urlErr)
	}
	if _, ok := errors.AsType[url.EscapeError](inner); ok {
		return UpstreamError(false, 0, urlErr)
	}
	if urlErr.Timeout() {
		return TimeoutError(true, isolateTransportContextErr(urlErr))
	}
	if errors.Is(inner, io.EOF) || errors.Is(inner, io.ErrUnexpectedEOF) {
		return UpstreamError(true, 0, isolateTransportContextErr(urlErr))
	}
	if _, ok := errors.AsType[*net.OpError](inner); ok {
		return UpstreamError(true, 0, isolateTransportContextErr(urlErr))
	}
	if _, ok := errors.AsType[*net.DNSError](inner); ok {
		return UpstreamError(true, 0, isolateTransportContextErr(urlErr))
	}
	return UpstreamError(false, 0, urlErr)
}

func isDeterministicTLSError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.SystemRootsError](err); ok {
		return true
	}
	return false
}

func isolateTransportContextErr(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("provider transport interrupted: %v", err)
	}
	return err
}

// SanitizeErrorText 将上游错误诊断正文折叠为单行并截断，避免超长文本污染日志。
func SanitizeErrorText(text string) string {
	detail := strings.Join(strings.Fields(text), " ")
	if len(detail) > maxErrorBodyBytes {
		return truncateUTF8(detail, maxErrorBodyBytes)
	}
	return detail
}

func truncateUTF8(text string, maxBytes int) string {
	end := 0
	for index := 0; index < len(text) && index < maxBytes; {
		_, size := utf8.DecodeRuneInString(text[index:])
		if index+size > maxBytes {
			break
		}
		index += size
		end = index
	}
	return text[:end] + "..."
}

// OpenAIRequestOptions 构造 OpenAI 协议族（Chat / Responses）共享的 SDK 请求选项。
func OpenAIRequestOptions(
	baseURL string,
	apiKey string,
	headers map[string]string,
	httpClient *http.Client,
) []option.RequestOption {
	opts := make([]option.RequestOption, 0, 5+len(headers))
	opts = append(
		opts,
		option.WithBaseURL(baseURL),
		option.WithAPIKey(apiKey),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	)
	if strings.HasPrefix(baseURL, "http://") {
		opts = append(opts, option.WithUnsafeAllowHTTP())
	}
	for k, v := range headers {
		opts = append(opts, option.WithHeader(k, v))
	}
	return opts
}

// ClassifyOpenAIRequestError 分类 OpenAI 协议族请求与建流阶段的错误。
func ClassifyOpenAIRequestError(ctx context.Context, protocol string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*openai.Error](err); ok {
		return openAIHTTPError(protocol, apiErr)
	}
	return ClassifyNonAPIError(err)
}

// ClassifyOpenAIStreamError 分类 OpenAI 协议族 SSE 读流阶段错误。
func ClassifyOpenAIStreamError(ctx context.Context, protocol string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if streamErr, ok := errors.AsType[*ssestream.StreamError](err); ok {
		return openAISSEError(protocol, streamErr)
	}
	return ClassifyNonAPIError(err)
}

func openAIHTTPError(protocol string, apiErr *openai.Error) error {
	retryable := IsRetryableHTTPStatus(apiErr.StatusCode) ||
		IsRetryableErrorCode(apiErr.Type) ||
		IsRetryableErrorCode(apiErr.Code)

	var retryAfter time.Duration
	if apiErr.Response != nil {
		retryAfter = ParseRetryAfter(apiErr.Response.Header)
	}

	detail := SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = SanitizeErrorText(apiErr.RawJSON())
	}
	tag := apiErr.Code
	if tag == "" {
		tag = apiErr.Type
	}
	var cause error
	switch {
	case tag != "" && detail != "":
		cause = fmt.Errorf("%s request failed with HTTP %d (%s): %s", protocol, apiErr.StatusCode, tag, detail)
	case detail != "":
		cause = fmt.Errorf("%s request failed with HTTP %d: %s", protocol, apiErr.StatusCode, detail)
	default:
		cause = fmt.Errorf(
			"%s request failed with HTTP %d: %s",
			protocol,
			apiErr.StatusCode,
			http.StatusText(apiErr.StatusCode),
		)
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return core.NewError(
			core.ErrUnauthorized,
			"模型服务商鉴权失败，请检查 API Key 或访问权限。",
			cause,
		)
	}
	return UpstreamError(retryable, retryAfter, cause)
}

func openAISSEError(protocol string, streamErr *ssestream.StreamError) error {
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(streamErr.Event.Data, &envelope) == nil &&
		(envelope.Error.Type != "" || envelope.Error.Code != "" || envelope.Error.Message != "") {
		retryable := IsRetryableErrorCode(envelope.Error.Type) ||
			IsRetryableErrorCode(envelope.Error.Code)
		tag := envelope.Error.Code
		if tag == "" {
			tag = envelope.Error.Type
		}
		detail := SanitizeErrorText(envelope.Error.Message)
		switch {
		case tag != "" && detail != "":
			return UpstreamError(retryable, 0, fmt.Errorf("%s upstream error (%s): %s", protocol, tag, detail))
		case tag != "":
			return UpstreamError(retryable, 0, fmt.Errorf("%s upstream error (%s)", protocol, tag))
		default:
			return UpstreamError(retryable, 0, fmt.Errorf("%s upstream error: %s", protocol, detail))
		}
	}
	return UpstreamError(
		false,
		0,
		fmt.Errorf("%s stream error: %s", protocol, SanitizeErrorText(streamErr.Message)),
	)
}
