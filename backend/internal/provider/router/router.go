package router

import (
	"context"
	"fmt"
	"net/http"
	"praxis/internal/model"
	"praxis/internal/provider"
	"praxis/internal/provider/anthropic"
	"praxis/internal/provider/openai_chat"
	"praxis/internal/provider/openai_responses"
	"praxis/internal/provider/streaming"
)

// Credentials 提供应用已加载的凭据，不直接读取配置文件。
type Credentials interface {
	ProviderKey(string) string
}

type Dependencies struct {
	Credentials  Credentials
	HTTPClient   *http.Client
	Warnf        func(string, ...any)
	StreamLimits streaming.Limits
}

// Router 由应用统一持有并供各会话并发复用，不保存模型选择、请求或解码状态。
type Router struct {
	credentials Credentials
	client      *http.Client
	warnf       func(string, ...any)
	limits      streaming.Limits
}

// New 保存装配层提供的共享依赖；具体协议及凭据由请求中的模型参数确定。
func New(deps Dependencies) *Router {
	return &Router{
		credentials: deps.Credentials,
		client:      deps.HTTPClient,
		warnf:       deps.Warnf,
		limits:      deps.StreamLimits,
	}
}

var _ provider.Provider = (*Router)(nil)

// Stream 选择本次请求的协议并发起模型调用，事件通道和解码状态仅属于本次调用。
func (r *Router) Stream(ctx context.Context, request provider.Request) (<-chan provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	config := request.Model
	apiKey := r.credentials.ProviderKey(config.ProviderID)
	if apiKey == "" {
		return nil, fmt.Errorf("API key is not configured for provider %q", config.ProviderID)
	}
	var protocol provider.Provider
	switch model.APIFormat(config.APIFormat) {
	case model.APIFormatAnthropicMessages:
		protocol = anthropicmessages.New(anthropicmessages.Config{
			BaseURL: config.BaseURL,
			APIKey:  apiKey,
		}, anthropicmessages.Dependencies{
			HTTPClient:   r.client,
			Warnf:        r.warnf,
			StreamLimits: r.limits,
		})
	case model.APIFormatOpenAIChatCompletions:
		protocol = openaichat.New(openaichat.Config{
			BaseURL: config.BaseURL,
			APIKey:  apiKey,
		}, openaichat.Dependencies{
			HTTPClient:   r.client,
			Warnf:        r.warnf,
			StreamLimits: r.limits,
		})
	case model.APIFormatOpenAIResponses:
		protocol = openairesponses.New(openairesponses.Config{
			BaseURL: config.BaseURL,
			APIKey:  apiKey,
		}, openairesponses.Dependencies{
			HTTPClient:   r.client,
			Warnf:        r.warnf,
			StreamLimits: r.limits,
		})
	default:
		return nil, fmt.Errorf("unsupported model API format %q", config.APIFormat)
	}
	return protocol.Stream(ctx, request)
}
