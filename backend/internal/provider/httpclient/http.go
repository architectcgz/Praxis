// Package httpclient 提供遵循全局代理策略的模型 HTTP 客户端（区分普通请求与流式读空闲超时）及上游错误脱敏。
package httpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"praxis/core"
)

// ErrStreamIdleTimeout 表示流式响应在相邻字节间超过允许的最大空闲等待时间。
var ErrStreamIdleTimeout = errors.New("provider response stream idle timeout")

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

// Timeouts 定义模型 HTTP 连接池、响应头与流式读空闲超时参数。
type Timeouts struct {
	Connect        time.Duration
	KeepAlive      time.Duration
	IdleConnection time.Duration
	ResponseHeader time.Duration
	StreamIdle     time.Duration
}

// Client 持有共享底层连接池的普通与流式 HTTP 客户端，无请求态可变字段，可并发复用。
// 普通请求（Do）受调用方 ctx 超时控制；流式请求（DoStream）额外启用 StreamTransport 读空闲超时。
type Client struct {
	transport *http.Transport
	standard  *http.Client
	stream    *http.Client
}

// NewClient 按全局代理策略与超时参数构造模型 HTTP 客户端。
func NewClient(proxy Proxy, timeouts Timeouts) *Client {
	dialer := net.Dialer{
		Timeout:   timeouts.Connect,
		KeepAlive: timeouts.KeepAlive,
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       timeouts.IdleConnection,
		TLSHandshakeTimeout:   timeouts.Connect,
		ResponseHeaderTimeout: timeouts.ResponseHeader,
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
	return &Client{
		transport: transport,
		standard:  &http.Client{Transport: transport},
		stream: &http.Client{
			Transport: StreamTransport{
				Transport:   transport,
				IdleTimeout: timeouts.StreamIdle,
			},
		},
	}
}

// Do 发起普通 HTTP 请求（用于非流式 Complete），生命周期与超时直接受 req.Context() 控制。
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.standard.Do(req)
}

// DoStream 发起流式 HTTP 请求（用于 SSE Stream），对响应体单次 Read 应用读空闲超时。
func (c *Client) DoStream(req *http.Request) (*http.Response, error) {
	return c.stream.Do(req)
}

// CloseIdleConnections 释放共享传输层上的全部空闲连接。
func (c *Client) CloseIdleConnections() {
	if c == nil || c.transport == nil {
		return
	}
	c.transport.CloseIdleConnections()
}

// DoJSON 执行单次非流式 JSON HTTP 请求并完成 B4 边界校验：2xx、application/json 与响应体上限。
func (c *Client) DoJSON(
	req *http.Request,
	maxResponseBytes int,
	maxErrorBodyBytes int,
) ([]byte, error) {
	ctx := req.Context()
	resp, err := c.Do(req)
	if err != nil {
		return nil, ClassifyTransportError(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, DecodeErrorResponse(resp, maxErrorBodyBytes)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil, ContractError(fmt.Errorf(
			"provider returned unexpected content-type %q",
			resp.Header.Get("Content-Type"),
		))
	}

	limit := int64(maxResponseBytes)
	var body []byte
	if limit > 0 {
		body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	} else {
		body, err = io.ReadAll(resp.Body)
	}
	if err != nil {
		return nil, ClassifyTransportError(ctx, err)
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, ContractError(fmt.Errorf("provider JSON response exceeds %d bytes", maxResponseBytes))
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, ContractError(errors.New("provider returned empty JSON response body"))
	}
	return body, nil
}

// StreamTransport 限制响应体单次等待数据的时间，不限制持续到达数据的长流。
type StreamTransport struct {
	Transport   *http.Transport
	IdleTimeout time.Duration
}

// RoundTrip 发起请求并为响应体包装单次读取空闲超时保护。
func (t StreamTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	parent := request.Context()
	ctx, cancel := context.WithCancel(parent)
	response, err := t.Transport.RoundTrip(request.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = &idleBody{
		ReadCloser: response.Body,
		parent:     parent,
		timeout:    t.IdleTimeout,
		cancel:     cancel,
	}
	return response, nil
}

// CloseIdleConnections 转发清理底层传输层空闲连接。
func (t StreamTransport) CloseIdleConnections() { t.Transport.CloseIdleConnections() }

type idleBody struct {
	io.ReadCloser
	parent   context.Context
	timeout  time.Duration
	cancel   context.CancelFunc
	timedOut atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	var timer *time.Timer
	if b.timeout > 0 {
		// 取消本次 HTTP 请求以中断底层读取，不依赖响应体的 Close 是否阻塞等待 Read。
		timer = time.AfterFunc(b.timeout, func() {
			b.timedOut.Store(true)
			b.cancel()
		})
	}
	n, err := b.ReadCloser.Read(p)
	if timer != nil {
		timer.Stop()
	}
	// HTTP/2 被取消时可能只返回响应体已关闭；补回外层取消原因并保留底层错误。
	if parentErr := b.parent.Err(); err != nil && parentErr != nil && !errors.Is(err, parentErr) {
		return n, fmt.Errorf("provider response read interrupted: %w: %w", parentErr, err)
	}
	if err != nil && !errors.Is(err, io.EOF) && b.timedOut.Load() && b.parent.Err() == nil {
		return n, fmt.Errorf(
			"provider response stream idle for %s: %w: %w",
			b.timeout,
			ErrStreamIdleTimeout,
			os.ErrDeadlineExceeded,
		)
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

// MarkRetryable 将错误标注为可由上层重试包装器按退避策略重试的瞬态故障。
func MarkRetryable(err error) error {
	if err == nil {
		return nil
	}
	if _, already := errors.AsType[retryableError](err); already {
		return err
	}
	return retryableError{cause: err}
}

// IsRetryable 判断错误是否为可重试的模型瞬态故障；外层 ctx 取消/超时与契约/鉴权错一律不可重试。
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	switch core.CodeOf(err) {
	case core.ErrConfigurationInvalid,
		core.ErrExecutionContractError,
		core.ErrContractError:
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

// ContractError 构造不可重试的协议违背或本地请求构造错误（execution_contract_error）。
func ContractError(cause error) error {
	return core.NewError(core.ErrExecutionContractError, nil, cause)
}

// ProviderError 构造上游服务商错误（execution_provider_error），按 retryable 显式标注可重试性。
func ProviderError(params map[string]any, retryable bool, cause error) error {
	if retryable {
		cause = MarkRetryable(cause)
	}
	return core.NewError(core.ErrExecutionProviderError, params, cause)
}

// ClassifyTransportError 将网络、EOF 与流空闲超时归一为可重试 provider 错误；外层 ctx 中止原样返回。
func ClassifyTransportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if _, already := errors.AsType[*core.Error](err); already {
		return err
	}
	var params map[string]any
	if errors.Is(err, ErrStreamIdleTimeout) {
		params = map[string]any{core.ErrParamReason: "timeout"}
	}
	return ProviderError(params, true, err)
}

// DecodeErrorResponse 限长读取非 2xx 错误响应正文仅写入内部 Cause 供诊断日志，对外只暴露 httpStatus。
func DecodeErrorResponse(response *http.Response, maxBodyBytes int) error {
	defer response.Body.Close()
	limit := int64(maxBodyBytes)
	var (
		body []byte
		err  error
	)
	if limit > 0 {
		body, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	} else {
		body, err = io.ReadAll(response.Body)
	}

	var detailErr error
	if err != nil {
		detailErr = fmt.Errorf(
			"provider request failed with HTTP %d: %s (read response body: %v)",
			response.StatusCode,
			http.StatusText(response.StatusCode),
			err,
		)
	} else {
		detail := strings.Join(strings.Fields(string(body)), " ")
		if maxBodyBytes > 0 && len(detail) > maxBodyBytes {
			detail = truncateUTF8(detail, maxBodyBytes)
		}
		if detail != "" {
			detailErr = fmt.Errorf(
				"provider request failed with HTTP %d: %s: %s",
				response.StatusCode,
				http.StatusText(response.StatusCode),
				detail,
			)
		} else {
			detailErr = fmt.Errorf(
				"provider request failed with HTTP %d: %s",
				response.StatusCode,
				http.StatusText(response.StatusCode),
			)
		}
	}
	return ProviderError(
		map[string]any{core.ErrParamHTTPStatus: response.StatusCode},
		IsRetryableHTTPStatus(response.StatusCode),
		detailErr,
	)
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
