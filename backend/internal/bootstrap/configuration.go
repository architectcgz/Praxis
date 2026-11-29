package bootstrap

import (
	"context"
	"maps"
	"net"
	"net/http"
	"praxis/internal/config"
	"praxis/internal/logging"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/router"
	"praxis/internal/provider/streaming"
	configurationservice "praxis/internal/service/configuration"
	"praxis/internal/tools"
)

// configuration 只加载配置并复用 HTTP 客户端；快照发布由配置服务负责。
type configuration struct {
	root     config.DataRoot
	registry *tools.ToolRegistry
	model    config.ModelRuntime
	logger   *logging.Logger

	// 客户端仅在串行加载时按代理配置复用，应用关闭并等待全部操作退出后统一释放。
	clients map[proxyKey]*http.Client
}

type proxyKey struct {
	fromEnvironment bool
	url             string
}

func newConfiguration(root config.DataRoot, registry *tools.ToolRegistry, runtime config.ModelRuntime, logger *logging.Logger) *configuration {
	return &configuration{
		root:     root,
		registry: registry,
		model:    runtime,
		logger:   logger,
		clients:  make(map[proxyKey]*http.Client),
	}
}

func (c *configuration) load(ctx context.Context) (*configurationservice.Snapshot, error) {
	root := c.root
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
	return &configurationservice.Snapshot{
		Models:      models.Catalog(),
		Definitions: definitions,
		Tools:       tools,
		ModelRouter: router.New(router.Dependencies{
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
