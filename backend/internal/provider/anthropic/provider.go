package anthropicmessages

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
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
		baseURL: cfg.BaseURL,
		apiKey:  cfg.APIKey,
		client:  client,
	}
}

var _ provider.Provider = (*Provider)(nil)

// Complete 发起单次非流式 JSON 请求（stream: false）并返回解码后的完整协议中立响应。
func (p *Provider) Complete(
	ctx context.Context,
	request provider.Request,
) (provider.Response, error) {
	payload, allowTools, err := buildPayload(request, false)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	httpRequest, err := p.newHTTPRequest(ctx, payload, "application/json")
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	body, err := p.client.DoJSON(httpRequest)
	if err != nil {
		return provider.Response{}, err
	}
	resp, err := decodeResponse(body, request.Model, allowTools)
	if err != nil {
		if _, already := errors.AsType[*core.Error](err); already {
			return resp, err
		}
		return provider.Response{}, httpclient.ContractError(err)
	}
	return resp, nil
}

// Stream 发起单次流式 SSE 请求（stream: true）并返回协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.StreamEvent, error) {
	payload, allowTools, err := buildPayload(request, true)
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	httpRequest, err := p.newHTTPRequest(ctx, payload, "text/event-stream")
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	response, err := streaming.Open(p.client, httpRequest)
	if err != nil {
		return nil, err
	}
	dec := decoder{
		target:     request.Model,
		allowTools: allowTools,
	}
	return streaming.Start(ctx, response, dec), nil
}

func (p *Provider) newHTTPRequest(
	ctx context.Context,
	payload []byte,
	accept string,
) (*http.Request, error) {
	httpRequest, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		p.baseURL+messagesEndpointPath,
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, fmt.Errorf("build anthropic request: %w", err)
	}
	httpRequest.Header.Set("x-api-key", p.apiKey)
	httpRequest.Header.Set("anthropic-version", anthropicVersion)
	httpRequest.Header.Set("content-type", "application/json")
	httpRequest.Header.Set("accept", accept)
	return httpRequest, nil
}
