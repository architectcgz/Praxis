// Package router 按目标模型的 APIFormat 无状态路由至具体协议实现，并在请求边界注入凭据。
package router

import (
	"context"
	"fmt"

	"praxis/core"
	"praxis/internal/provider"
	anthropicmessages "praxis/internal/provider/anthropic"
	"praxis/internal/provider/httpclient"
	openaichat "praxis/internal/provider/openai_chat"
	openairesponses "praxis/internal/provider/openai_responses"
	"praxis/internal/provider/streaming"
)

// Credentials 提供启动期只读凭据读取能力，隔离配置加载与协议路由。
type Credentials interface {
	ProviderKey(providerID string) string
}

// Dependencies 保存路由器的共享只读依赖；全部字段在构造后不可变。
type Dependencies struct {
	Credentials      Credentials
	HTTPClient       *httpclient.Client
	Warnf            func(string, ...any)
	StreamLimits     streaming.Limits
	MaxResponseBytes int
}

// Router 无状态并发安全地按协议分派 Complete 与 Stream 请求，并仅在请求边界注入 API Key。
type Router struct {
	credentials      Credentials
	client           *httpclient.Client
	warnf            func(string, ...any)
	limits           streaming.Limits
	maxResponseBytes int
}

// New 构造无状态模型协议路由器。
func New(deps Dependencies) *Router {
	return &Router{
		credentials:      deps.Credentials,
		client:           deps.HTTPClient,
		warnf:            deps.Warnf,
		limits:           deps.StreamLimits,
		maxResponseBytes: deps.MaxResponseBytes,
	}
}

var _ provider.Provider = (*Router)(nil)

// Complete 按目标模型协议路由并执行单次非流式 JSON 请求。
func (r *Router) Complete(
	ctx context.Context,
	request provider.Request,
) (provider.Response, error) {
	if err := ctx.Err(); err != nil {
		return provider.Response{}, err
	}
	protocol, err := r.resolveProtocol(request.Model)
	if err != nil {
		return provider.Response{}, err
	}
	return protocol.Complete(ctx, request)
}

// Stream 按目标模型协议路由并执行单次流式 SSE 请求。
func (r *Router) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.StreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	protocol, err := r.resolveProtocol(request.Model)
	if err != nil {
		return nil, err
	}
	return protocol.Stream(ctx, request)
}

func (r *Router) resolveProtocol(target core.ModelConfig) (provider.Provider, error) {
	var apiKey string
	if r.credentials != nil {
		apiKey = r.credentials.ProviderKey(target.ProviderID)
	}
	if apiKey == "" {
		return nil, core.NewError(
			core.ErrConfigurationInvalid,
			map[string]any{
				core.ErrParamProviderID: target.ProviderID,
				core.ErrParamReason:     "missing_credentials",
			},
			fmt.Errorf("API key is not configured for provider %q", target.ProviderID),
		)
	}
	switch target.APIFormat {
	case core.ProviderProtocolAnthropicMessages:
		return anthropicmessages.New(
			anthropicmessages.Config{
				BaseURL: target.BaseURL,
				APIKey:  apiKey,
			},
			anthropicmessages.Dependencies{
				HTTPClient:       r.client,
				Warnf:            r.warnf,
				StreamLimits:     r.limits,
				MaxResponseBytes: r.maxResponseBytes,
			},
		), nil
	case core.ProviderProtocolOpenAIChatCompletions:
		return openaichat.New(
			openaichat.Config{
				BaseURL: target.BaseURL,
				APIKey:  apiKey,
			},
			openaichat.Dependencies{
				HTTPClient:       r.client,
				Warnf:            r.warnf,
				StreamLimits:     r.limits,
				MaxResponseBytes: r.maxResponseBytes,
			},
		), nil
	case core.ProviderProtocolOpenAIResponses:
		return openairesponses.New(
			openairesponses.Config{
				BaseURL: target.BaseURL,
				APIKey:  apiKey,
			},
			openairesponses.Dependencies{
				HTTPClient:       r.client,
				Warnf:            r.warnf,
				StreamLimits:     r.limits,
				MaxResponseBytes: r.maxResponseBytes,
			},
		), nil
	default:
		return nil, httpclient.ContractError(
			fmt.Errorf("unsupported model API format %q", target.APIFormat),
		)
	}
}
