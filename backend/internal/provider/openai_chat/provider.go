// Package openaichat 基于 OpenAI 官方 Go SDK 适配 Chat Completions API（含中转站与国产模型兼容能力）。
package openaichat

import (
	"context"

	"github.com/openai/openai-go/v4"

	"praxis/internal/provider"
)

const protocolName = "openai chat"

// Provider 实现 OpenAI Chat Completions 的非流式 Complete 与流式 Stream 协议适配。
type Provider struct {
	baseURL string
	apiKey  string
	headers map[string]string
	client  *provider.HTTPClient
}

// New 按已解析端点凭据与共享 HTTP 客户端构造 OpenAI Chat 协议适配器，满足 provider.Factory 签名。
func New(cfg provider.EndpointConfig, client *provider.HTTPClient) provider.Provider {
	return &Provider{
		baseURL: provider.NormalizeBaseURL(cfg.BaseURL),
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
	params := buildParams(req, false)
	opts := provider.OpenAIRequestOptions(p.baseURL, p.apiKey, p.headers, p.client.Standard())
	service := openai.NewChatCompletionService(opts...)
	resp, err := service.New(ctx, params)
	if err != nil {
		return provider.Response{}, provider.ClassifyOpenAIRequestError(ctx, protocolName, err)
	}
	return decodeResponse(
		resp,
		req.Model.ProviderID,
		req.Model.ModelID,
		req.Model.Capabilities.ReasoningFormat,
		len(req.Tools) > 0,
	)
}

// Stream 发起单次流式 SSE 请求并返回有界协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	req provider.Request,
) (<-chan provider.StreamEvent, error) {
	params := buildParams(req, true)
	opts := provider.OpenAIRequestOptions(p.baseURL, p.apiKey, p.headers, p.client.StreamClient())
	service := openai.NewChatCompletionService(opts...)
	stream := service.NewStreaming(ctx, params)
	if err := stream.Err(); err != nil {
		_ = stream.Close()
		return nil, provider.ClassifyOpenAIRequestError(ctx, protocolName, err)
	}
	return provider.StartStream(ctx, stream, func(emit provider.EmitFunc) (provider.StopReason, error) {
		return decodeStream(
			ctx,
			stream,
			req.Model.ProviderID,
			req.Model.ModelID,
			req.Model.Capabilities.ReasoningFormat,
			len(req.Tools) > 0,
			emit,
		)
	}), nil
}
