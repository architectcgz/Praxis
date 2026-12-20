// Package anthropic 基于 Anthropic 官方 Go SDK 适配 Messages API 的非流式与流式模型调用。
package anthropic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"praxis/core"
	"praxis/internal/provider"
)

const (
	anthropicVersion           = "2023-06-01"
	defaultNonStreamingTimeout = 10 * time.Minute
)

// Provider 实现 Anthropic Messages API 的非流式 Complete 与流式 Stream 协议适配。
type Provider struct {
	baseURL string
	apiKey  string
	headers map[string]string
	client  *provider.HTTPClient
}

// New 按已解析端点凭据与共享 HTTP 客户端构造 Anthropic 协议适配器，满足 provider.Factory 签名。
func New(cfg provider.EndpointConfig, client *provider.HTTPClient) provider.Provider {
	return &Provider{
		baseURL: normalizeAnthropicBaseURL(cfg.BaseURL),
		apiKey:  cfg.APIKey,
		headers: cfg.Headers,
		client:  client,
	}
}

var _ provider.Provider = (*Provider)(nil)

// Complete 发起单次非流式 JSON 请求并返回解码后的完整协议中立响应。
func (p *Provider) Complete(
	ctx context.Context,
	req provider.Request,
) (provider.Response, error) {
	params := buildParams(req)
	opts := append(
		p.requestOptions(p.client.Standard()),
		option.WithRequestTimeout(nonStreamingTimeoutCeiling(ctx)),
		option.WithHeaderDel("X-Stainless-Timeout"),
	)
	service := sdk.NewMessageService(opts...)
	msg, err := service.New(ctx, params)
	if err != nil {
		return provider.Response{}, requestError(ctx, err)
	}
	return decodeResponse(msg, req.Model.ProviderID, req.Model.ModelID, len(req.Tools) > 0)
}

// Stream 发起单次流式 SSE 请求并返回有界协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	req provider.Request,
) (<-chan provider.StreamEvent, error) {
	params := buildParams(req)
	opts := append(
		p.requestOptions(p.client.StreamClient()),
		option.WithStreamIdleTimeout(0),
	)
	service := sdk.NewMessageService(opts...)
	stream := service.NewStreaming(ctx, params)
	if err := stream.Err(); err != nil {
		_ = stream.Close()
		return nil, requestError(ctx, err)
	}
	return provider.StartStream(ctx, stream, func(emit provider.EmitFunc) (provider.StopReason, error) {
		return decodeStream(ctx, stream, req.Model.ProviderID, req.Model.ModelID, len(req.Tools) > 0, emit)
	}), nil
}

func (p *Provider) requestOptions(httpClient *http.Client) []option.RequestOption {
	opts := make([]option.RequestOption, 0, 5+len(p.headers))
	opts = append(
		opts,
		option.WithBaseURL(p.baseURL),
		option.WithHeader("x-api-key", p.apiKey),
		option.WithHeader("anthropic-version", anthropicVersion),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	)
	for k, v := range p.headers {
		opts = append(opts, option.WithHeader(k, v))
	}
	return opts
}

// normalizeAnthropicBaseURL 去除尾斜杠与重复 /v1 后缀，使 SDK 拼接 v1/messages 后命中正确地址。
func normalizeAnthropicBaseURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	return strings.TrimSuffix(trimmed, "/v1")
}

func nonStreamingTimeoutCeiling(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 {
			return remaining + time.Minute
		}
	}
	return defaultNonStreamingTimeout
}

func requestError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		return httpError(apiErr)
	}
	return provider.ClassifyNonAPIError(err)
}

func httpError(apiErr *sdk.Error) error {
	errType := string(apiErr.Type())
	retryable := provider.IsRetryableHTTPStatus(apiErr.StatusCode) ||
		provider.IsRetryableErrorCode(errType) ||
		provider.IsRetryableErrorCode(string(apiErr.ErrorCode()))

	var retryAfter time.Duration
	if apiErr.Response != nil {
		retryAfter = provider.ParseRetryAfter(apiErr.Response.Header)
	}

	detail := provider.SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = provider.SanitizeErrorText(apiErr.RawJSON())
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
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return core.NewError(
			core.ErrUnauthorized,
			"模型服务商鉴权失败，请检查 API Key 或访问权限。",
			cause,
		)
	}
	return provider.UpstreamError(retryable, retryAfter, cause)
}
