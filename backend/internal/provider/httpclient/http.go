// Package httpclient 提供遵循全局代理策略的模型 HTTP 客户端（区分普通请求与流式读空闲超时）及传输与契约错误转换。
package httpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"praxis/core"
)

// errStreamIdleTimeout 表示流式响应在相邻字节间超过允许的最大空闲等待时间。
var errStreamIdleTimeout = errors.New("provider response stream idle timeout")

// ProxyMode 标识模型请求的网络代理策略。
type ProxyMode string

const (
	ProxyModeEnvironment ProxyMode = "environment"
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeExplicit    ProxyMode = "explicit"
)

// Proxy 保存模型请求使用的代理模式与可选显式代理地址。
type Proxy struct {
	Mode ProxyMode
	URL  *url.URL
}

const (
	connectTimeout        = 10 * time.Second
	connectionKeepAlive   = 30 * time.Second
	idleConnectionTimeout = 90 * time.Second
	responseHeaderTimeout = time.Minute
	streamIdleTimeout     = time.Minute
	maxErrorBodyBytes     = 16 << 10
)

// Client 持有共享底层连接池的普通与流式 HTTP 客户端，无请求态可变字段，可并发复用。
// 普通请求（Standard）受调用方 ctx 超时控制；流式请求（StreamClient）额外启用流式读空闲超时。
type Client struct {
	transport *http.Transport
	standard  *http.Client
	stream    *http.Client
}

// NewClient 按全局代理策略构造模型 HTTP 客户端。
func NewClient(proxy Proxy) *Client {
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
		transport.Proxy = http.ProxyURL(proxy.URL)
	default:
		transport.Proxy = http.ProxyFromEnvironment
	}
	return &Client{
		transport: transport,
		standard:  &http.Client{Transport: transport},
		stream: &http.Client{
			Transport: streamTransport{
				transport:   transport,
				idleTimeout: streamIdleTimeout,
			},
		},
	}
}

// Standard 返回遵循全局代理策略的标准 *http.Client，供非流式模型请求、联网工具与消息通道复用连接池。
func (c *Client) Standard() *http.Client {
	if c == nil {
		return http.DefaultClient
	}
	return c.standard
}

// StreamClient 返回带单次 Read 空闲超时保护的流式 *http.Client，供模型流式请求复用连接池。
func (c *Client) StreamClient() *http.Client {
	if c == nil {
		return http.DefaultClient
	}
	return c.stream
}

// CloseIdleConnections 释放共享传输层上的全部空闲连接。
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	c.transport.CloseIdleConnections()
}

// streamTransport 限制响应体单次等待数据的时间，不限制持续到达数据的长流。
type streamTransport struct {
	transport   *http.Transport
	idleTimeout time.Duration
}

// RoundTrip 发起请求并为响应体包装单次读取空闲超时保护。
func (t streamTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	parent := request.Context()
	ctx, cancel := context.WithCancel(parent)
	response, err := t.transport.RoundTrip(request.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = &idleBody{
		ReadCloser: response.Body,
		parent:     parent,
		timeout:    t.idleTimeout,
		cancel:     cancel,
	}
	return response, nil
}

type idleBody struct {
	io.ReadCloser
	parent   context.Context
	timeout  time.Duration
	cancel   context.CancelFunc
	timedOut atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	// 取消本次 HTTP 请求以中断底层读取，不依赖响应体的 Close 是否阻塞等待 Read。
	timer := time.AfterFunc(b.timeout, func() {
		b.timedOut.Store(true)
		b.cancel()
	})
	n, err := b.ReadCloser.Read(p)
	timer.Stop()
	// HTTP/2 被取消时可能只返回响应体已关闭；补回外层取消原因并用 %v 保留底层诊断文本，避免污染哨兵链。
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

// retryableError 标记底层瞬态故障，供 IsRetryable 精准识别，绝不改变外层错误码语义。
type retryableError struct {
	cause error
}

func (e retryableError) Error() string { return e.cause.Error() }

func (e retryableError) Unwrap() error { return e.cause }

// IsRetryable 判断错误是否为可重试的模型瞬态故障；外层 ctx 取消/超时与非瞬态错误一律不可重试。
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	_, ok := errors.AsType[retryableError](err)
	return ok
}

// IsRetryableHTTPStatus 判断 HTTP 非 2xx 状态码是否属于瞬态可重试错误（408 / 429 / 5xx）。
func IsRetryableHTTPStatus(statusCode int) bool {
	return statusCode == http.StatusRequestTimeout ||
		statusCode == http.StatusTooManyRequests ||
		(statusCode >= http.StatusInternalServerError && statusCode <= 599)
}

// IsRetryableErrorCode 判断上游返回的结构化错误码或错误类型是否属于可重试的瞬态故障。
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

// ContractError 构造不可重试的协议违背或本地请求构造错误（execution_contract_error）。
func ContractError(cause error) error {
	return core.NewError(core.ErrExecutionContractError, nil, cause)
}

// ProviderError 构造上游服务商错误（execution_provider_error），按 retryable 显式标注可重试性。
func ProviderError(params map[string]any, retryable bool, cause error) error {
	if retryable {
		cause = retryableError{cause: cause}
	}
	return core.NewError(core.ErrExecutionProviderError, params, cause)
}

// NonAPIError 转换非上游 API 业务错误：外层 ctx 中止原样透传，传输断连与流空闲超时转为可重试 provider 错误，其余按契约错误返回。
func NonAPIError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, errStreamIdleTimeout) {
		return transportError(err)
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
	text := err.Error()
	if strings.Contains(text, "error parsing response json:") ||
		strings.Contains(text, "expected destination type") {
		return ContractError(err)
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return transportError(err)
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return transportError(err)
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(text, "error reading response body:") {
		return transportError(err)
	}
	return ContractError(err)
}

func transportError(err error) error {
	var params map[string]any
	if errors.Is(err, errStreamIdleTimeout) || errors.Is(err, context.DeadlineExceeded) {
		params = map[string]any{core.ErrParamReason: "timeout"}
	}
	// 外层 ctx 仍有效时隔离底层传输偶发的内部取消/超时哨兵，防止被上层误判为调用方中止或阻断重试。
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("provider transport interrupted: %v", err)
	}
	return ProviderError(params, true, err)
}

// SanitizeErrorText 将上游错误诊断文本折叠为单行并按上限截断，供内部日志记录，避免超长正文污染日志。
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
