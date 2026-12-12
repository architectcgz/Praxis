package bootstrap

import (
	"context"

	"praxis/internal/config"
	"praxis/internal/modelcall"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/router"
	"praxis/internal/provider/streaming"
	"praxis/internal/tools"
)

// LoadInitialConfig 在数据根就绪后以 O_EXCL 补齐缺失配置，再只读加载全进程共享配置。
func LoadInitialConfig(
	ctx context.Context,
	root config.DataRoot,
	registry *tools.ToolRegistry,
) (*config.Config, error) {
	if err := root.InitializeDefaults(ctx); err != nil {
		return nil, err
	}
	return config.Load(ctx, root, registry)
}

// newModelClient 按启动期代理与超时策略组装底层 HTTP 客户端、协议路由器与非侵入计时模型调用器。
func newModelClient(cfg *config.Config, policy config.Policy) (*httpclient.Client, modelcall.Client) {
	httpClient := httpclient.NewClient(
		mapProxy(cfg.Settings.Proxy),
		httpclient.Timeouts{
			Connect:        policy.Model.ConnectTimeout,
			KeepAlive:      policy.Model.ConnectionKeepAlive,
			IdleConnection: policy.Model.IdleConnectionTimeout,
			ResponseHeader: policy.Model.ResponseHeaderTimeout,
			StreamIdle:     policy.Model.StreamIdleTimeout,
		},
	)
	modelRouter := router.New(router.Dependencies{
		Credentials: cfg.Credentials,
		HTTPClient:  httpClient,
		StreamLimits: streaming.Limits{
			MaxFrameBytes:       policy.Model.Stream.MaxFrameBytes,
			EventBufferCapacity: policy.Model.Stream.EventBufferCapacity,
			MaxErrorBodyBytes:   policy.Model.Stream.MaxErrorBodyBytes,
		},
		MaxResponseBytes: policy.Model.MaxResponseBytes,
	})
	return httpClient, modelcall.WithTiming(modelcall.NewClient(modelRouter))
}

func mapProxy(proxy config.Proxy) httpclient.Proxy {
	switch proxy.Mode {
	case config.ProxyModeDirect:
		return httpclient.Proxy{Mode: httpclient.ProxyModeDirect}
	case config.ProxyModeExplicit:
		return httpclient.Proxy{
			Mode: httpclient.ProxyModeExplicit,
			URL:  proxy.URL,
		}
	default:
		return httpclient.Proxy{Mode: httpclient.ProxyModeEnvironment}
	}
}
