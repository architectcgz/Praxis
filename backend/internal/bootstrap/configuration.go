package bootstrap

import (
	"context"
	"maps"
	"net"
	"net/http"
	"praxis/internal/config"
	"praxis/internal/engine/session"
	"praxis/internal/logging"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/router"
	"praxis/internal/provider/streaming"
	"praxis/internal/tools"
	"sync"
)

// configuration 持有固定工具、进程策略与全局 HTTP 客户端，每次加载返回独立的会话快照。
type configuration struct {
	registry *tools.ToolRegistry
	model    config.ModelRuntime
	logger   *logging.Logger

	// 按已使用的代理配置复用客户端，保留至应用退出，避免配置切换影响旧快照。
	clientsMu sync.Mutex
	clients   map[proxyKey]*http.Client
}

type proxyKey struct {
	fromEnvironment bool
	url             string
}

func loadConfiguration(ctx context.Context, root config.DataRoot, runtime config.Runtime, logger *logging.Logger, extensions []tools.Tool) (*configuration, error) {
	registry, err := buildToolRegistry(runtime.Tools, extensions)
	if err != nil {
		return nil, err
	}
	loader := &configuration{
		registry: registry,
		model:    runtime.Model,
		logger:   logger,
		clients:  make(map[proxyKey]*http.Client),
	}
	if _, err := loader.loadSessionConfiguration(ctx, root); err != nil {
		return nil, err
	}
	return loader, nil
}

func (c *configuration) loadSessionConfiguration(ctx context.Context, root config.DataRoot) (*session.Configuration, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	settings, err := config.LoadSettings(root.SettingsFile)
	if err != nil {
		return nil, err
	}
	models, err := config.LoadModels(root.ModelProvidersConfig, root.ModelCredentialsFile)
	if err != nil {
		return nil, err
	}
	definitions, err := config.LoadAgentDefinitions(root.AgentDefinitions)
	if err != nil {
		return nil, err
	}
	tools, err := config.LoadTools(root.ToolConfig, c.registry)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &session.Configuration{
		Models:      models.Catalog(),
		Definitions: definitions,
		Tools:       tools,
		Provider: router.New(router.Dependencies{
			Credentials: models.Credentials(),
			HTTPClient:  c.providerClient(settings.Proxy),
			Warnf:       c.logger.Warnf,
			StreamLimits: streaming.Limits{
				MaxFrameBytes:       c.model.Stream.MaxFrameBytes,
				EventBufferCapacity: c.model.Stream.EventBufferCapacity,
				MaxErrorBodyBytes:   c.model.Stream.MaxErrorBodyBytes,
			},
		}),
		GlobalApprovalMode: settings.ApprovalMode,
	}, nil
}

func (c *configuration) providerClient(proxy config.Proxy) *http.Client {
	key := proxyKey{fromEnvironment: proxy.FromEnvironment}
	if proxy.URL != nil {
		key.url = proxy.URL.String()
	}
	c.clientsMu.Lock()
	defer c.clientsMu.Unlock()
	if client := c.clients[key]; client != nil {
		return client
	}
	policy := c.model
	dialer := net.Dialer{
		Timeout:   policy.ConnectTimeout,
		KeepAlive: policy.ConnectionKeepAlive,
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       policy.IdleConnectionTimeout,
		TLSHandshakeTimeout:   policy.ConnectTimeout,
		ResponseHeaderTimeout: policy.ResponseHeaderTimeout,
	}
	switch {
	case proxy.FromEnvironment:
		transport.Proxy = http.ProxyFromEnvironment
	case proxy.URL != nil:
		transport.Proxy = http.ProxyURL(proxy.URL)
	}
	client := &http.Client{Transport: httpclient.StreamTransport{
		Transport:   transport,
		IdleTimeout: policy.StreamIdleTimeout,
	}}
	c.clients[key] = client
	return client
}

// closeIdleConnections 由应用在配置加载与执行全部退出后调用。
func (c *configuration) closeIdleConnections() {
	for client := range maps.Values(c.clients) {
		client.CloseIdleConnections()
	}
}
