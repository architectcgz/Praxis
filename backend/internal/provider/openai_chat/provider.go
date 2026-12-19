// Package openaichat 基于 OpenAI 官方 Go SDK 适配 Chat Completions API 的非流式 Complete 与流式 Stream 调用。
package openaichat

import (
	"context"

	"github.com/openai/openai-go/v4"

	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/openaisdk"
	"praxis/internal/provider/streaming"
)

const protocolName = "openai chat"

// Config 保存已校验的 OpenAI Chat Completions 服务端点与单次请求凭据。
type Config struct {
	BaseURL string
	APIKey  string
}

// Provider 实现 OpenAI Chat Completions 的非流式 Complete 与流式 Stream 协议适配。
type Provider struct {
	baseURL string
	apiKey  string
	client  *httpclient.Client
}

// New 使用已校验端点、凭据与共享 HTTP 客户端创建 OpenAI Chat Completions 协议适配器。
func New(cfg Config, client *httpclient.Client) *Provider {
	return &Provider{
		baseURL: openaisdk.NormalizeBaseURL(cfg.BaseURL),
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
	params, allowTools, err := buildParams(request, false)
	if err != nil {
		return provider.Response{}, httpclient.ContractError(err)
	}
	opts := openaisdk.RequestOptions(p.baseURL, p.apiKey, p.client.Standard())
	service := openai.NewChatCompletionService(opts...)
	resp, err := service.New(ctx, params)
	if err != nil {
		return provider.Response{}, openaisdk.RequestError(ctx, protocolName, err)
	}
	return decodeResponse(resp, allowTools)
}

// Stream 发起单次流式 SSE 请求并返回协议中立事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.StreamEvent, error) {
	params, allowTools, err := buildParams(request, true)
	if err != nil {
		return nil, httpclient.ContractError(err)
	}
	opts := openaisdk.RequestOptions(p.baseURL, p.apiKey, p.client.StreamClient())
	service := openai.NewChatCompletionService(opts...)
	stream := service.NewStreaming(ctx, params)
	if err := stream.Err(); err != nil {
		_ = stream.Close()
		return nil, openaisdk.RequestError(ctx, protocolName, err)
	}
	return streaming.Start(ctx, stream, func(emit streaming.EmitFunc) (provider.StopReason, error) {
		return decodeStream(ctx, stream, allowTools, emit)
	}), nil
}
