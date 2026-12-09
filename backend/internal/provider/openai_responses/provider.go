package openairesponses

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
)

// Config 保存已校验的 OpenAI Responses 服务端点与单次请求凭据。
type Config struct {
	BaseURL string
	APIKey  string
}

// Dependencies 保存共享 HTTP 客户端、限长策略与诊断日志回调。
type Dependencies struct {
	HTTPClient       *httpclient.Client
	Warnf            func(string, ...any)
	StreamLimits     streaming.Limits
	MaxResponseBytes int
}

// Provider 实现 OpenAI Responses 的非流式 Complete 与流式 Stream 协议适配。
type Provider struct {
	baseURL          string
	apiKey           string
	client           *httpclient.Client
	warnf            func(string, ...any)
	limits           streaming.Limits
	maxResponseBytes int
}

// New 使用已校验端点与凭据创建 OpenAI Responses 协议适配器。
func New(cfg Config, deps Dependencies) *Provider {
	return &Provider{
		baseURL:          cfg.BaseURL,
		apiKey:           cfg.APIKey,
		client:           deps.HTTPClient,
		warnf:            deps.Warnf,
		limits:           deps.StreamLimits,
		maxResponseBytes: deps.MaxResponseBytes,
	}
}

var _ provider.Provider = (*Provider)(nil)

// Complete 发起单次非流式 JSON 请求（stream: false）并返回解码后的完整协议中立响应。
func (p *Provider) Complete(
	ctx context.Context,
	request provider.Request,
) (provider.Response, error) {
	if err := ctx.Err(); err != nil {
		return provider.Response{}, err
	}
	encoded, err := buildPayload(request, false)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	httpRequest, err := p.newHTTPRequest(ctx, encoded.payload, "application/json")
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	sensitive := sensitiveStateValues(request.Messages)
	body, err := p.client.DoJSON(httpRequest, p.maxResponseBytes, p.limits.MaxErrorBodyBytes)
	if err != nil {
		return provider.Response{}, streaming.RedactError(err, sensitive)
	}
	response, err := decodeResponse(
		body,
		request.Model,
		encoded.allowTools,
		encoded.allowToolSearch,
		p.warnf,
	)
	if err != nil {
		return provider.Response{}, streaming.RedactError(err, sensitive)
	}
	return response, nil
}

// Stream 发起单次流式 SSE 请求（stream: true）并返回协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	encoded, err := buildPayload(request, true)
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	httpRequest, err := p.newHTTPRequest(ctx, encoded.payload, "text/event-stream")
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	sensitive := sensitiveStateValues(request.Messages)
	response, err := p.limits.Open(p.client, httpRequest)
	if err != nil {
		return nil, streaming.RedactError(err, sensitive)
	}
	dec := decoder{
		warnf:           p.warnf,
		target:          request.Model,
		allowTools:      encoded.allowTools,
		allowToolSearch: encoded.allowToolSearch,
	}
	return p.limits.Start(ctx, response, dec, sensitive...), nil
}

func (p *Provider) newHTTPRequest(
	ctx context.Context,
	payload []byte,
	accept string,
) (*http.Request, error) {
	httpRequest, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		p.baseURL+responsesEndpointPath,
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, fmt.Errorf("build openai responses request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", accept)
	return httpRequest, nil
}
