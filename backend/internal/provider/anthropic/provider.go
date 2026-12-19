// Package anthropicmessages 基于 Anthropic 官方 Go SDK 适配 Messages API 的非流式 Complete 与流式 Stream 调用。
package anthropicmessages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
)

const (
	anthropicVersion           = "2023-06-01"
	defaultNonStreamingTimeout = 10 * time.Minute
)

// Config 保存已校验的 Anthropic Messages 服务端点与单次请求凭据。
type Config struct {
	BaseURL string
	APIKey  string
}

// Provider 实现 Anthropic Messages 的非流式 Complete 与流式 Stream 协议适配。
type Provider struct {
	baseURL string
	apiKey  string
	client  *httpclient.Client
}

// New 使用已校验端点、凭据与共享 HTTP 客户端创建 Anthropic Messages 协议适配器。
func New(cfg Config, client *httpclient.Client) *Provider {
	return &Provider{
		baseURL: normalizeBaseURL(cfg.BaseURL),
		apiKey:  cfg.APIKey,
		client:  client,
	}
}

var _ provider.Provider = (*Provider)(nil)

// Complete 发起单次非流式 JSON 请求并返回解码后的完整协议中立响应。
func (p *Provider) Complete(
	ctx context.Context,
	request provider.Request,
) (provider.Response, error) {
	params, allowTools, err := buildParams(request)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	opts := append(
		p.requestOptions(p.client.Standard()),
		// 显式指定非流式超时上限以跳过 SDK 本地拒发检查，移除多余超时提示头，真实超时由外层 ctx 决定。
		option.WithRequestTimeout(nonStreamingTimeoutCeiling(ctx)),
		option.WithHeaderDel("X-Stainless-Timeout"),
	)
	service := anthropic.NewMessageService(opts...)
	msg, err := service.New(ctx, params)
	if err != nil {
		return provider.Response{}, requestError(ctx, err)
	}
	return decodeResponse(msg, request.Model, allowTools)
}

// Stream 发起单次流式 SSE 请求并返回协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.StreamEvent, error) {
	params, allowTools, err := buildParams(request)
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	opts := append(
		p.requestOptions(p.client.StreamClient()),
		// 关闭 SDK 内置 5 分钟流空闲超时，统一由 httpclient.StreamClient 的 1 分钟读空闲超时接管。
		option.WithStreamIdleTimeout(0),
	)
	service := anthropic.NewMessageService(opts...)
	stream := service.NewStreaming(ctx, params)
	if err := stream.Err(); err != nil {
		_ = stream.Close()
		return nil, requestError(ctx, err)
	}
	return streaming.Start(ctx, stream, func(emit streaming.EmitFunc) (provider.StopReason, error) {
		return decodeStream(ctx, stream, request.Model, allowTools, emit)
	}), nil
}

func (p *Provider) requestOptions(httpClient *http.Client) []option.RequestOption {
	return []option.RequestOption{
		option.WithBaseURL(p.baseURL),
		option.WithHeader("x-api-key", p.apiKey),
		option.WithHeader("anthropic-version", anthropicVersion),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	}
}

// normalizeBaseURL 去除尾部斜杠与重复的 /v1 后缀，确保 SDK 拼接 v1/messages 后命中预期端点。
func normalizeBaseURL(raw string) string {
	trimmed := strings.TrimRight(raw, "/")
	return strings.TrimSuffix(trimmed, "/v1")
}

// nonStreamingTimeoutCeiling 返回略晚于 ctx 截止时间的超时上限，避免 SDK 子超时与外层竞争或抬升短超时。
func nonStreamingTimeoutCeiling(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 {
			return remaining + time.Minute
		}
	}
	return defaultNonStreamingTimeout
}

// requestError 处理 HTTP 请求与建流阶段的错误：依次处理外层取消、HTTP 非 2xx API 错误与传输/解码错误。
func requestError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*anthropic.Error](err); ok {
		return httpError(apiErr)
	}
	return httpclient.NonAPIError(ctx, err)
}

func httpError(apiErr *anthropic.Error) error {
	var params map[string]any
	if apiErr.StatusCode >= http.StatusBadRequest {
		params = map[string]any{core.ErrParamHTTPStatus: apiErr.StatusCode}
	}
	errType := string(apiErr.Type())
	retryable := httpclient.IsRetryableHTTPStatus(apiErr.StatusCode) ||
		httpclient.IsRetryableErrorCode(errType) ||
		httpclient.IsRetryableErrorCode(string(apiErr.ErrorCode()))

	detail := httpclient.SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = httpclient.SanitizeErrorText(apiErr.RawJSON())
	}
	var cause error
	switch {
	case errType != "" && detail != "":
		cause = fmt.Errorf("anthropic request failed with HTTP %d (%s): %s", apiErr.StatusCode, errType, detail)
	case detail != "":
		cause = fmt.Errorf("anthropic request failed with HTTP %d: %s", apiErr.StatusCode, detail)
	default:
		cause = fmt.Errorf(
			"anthropic request failed with HTTP %d: %s",
			apiErr.StatusCode,
			http.StatusText(apiErr.StatusCode),
		)
	}
	return httpclient.ProviderError(params, retryable, cause)
}
