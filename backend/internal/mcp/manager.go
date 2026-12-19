// Package mcp 管理标准 MCP（Model Context Protocol）客户端连接生命周期、动态工具刷新与 Tool 协议适配。
package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"praxis/internal/config"
	"praxis/internal/tools"
)

const (
	clientImplementationName    = "praxis"
	clientImplementationVersion = "1.0.0"

	connectTimeout           = 15 * time.Second
	refreshTimeout           = 15 * time.Second
	stdioTerminateDuration   = 5 * time.Second
	httpDialTimeout          = 10 * time.Second
	httpKeepAlive            = 30 * time.Second
	httpIdleConnTimeout      = 90 * time.Second
	maxStderrLogLineBytes    = 4096
	externalToolSourcePrefix = "mcp:"
)

// Manager 托管全部已启用 MCP Server 的会话连接、list_changed 刷新与退出清理。
type Manager struct {
	ctx       context.Context
	cancel    context.CancelFunc
	transport *http.Transport

	mu        sync.Mutex
	runners   []*serverRunner
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// remoteToolPolicy 保存刷新与适配远程 MCP 工具所需的非敏感窄配置，避免在长驻对象中保留 Env 与 Headers 凭据。
type remoteToolPolicy struct {
	serverName    string
	timeout       time.Duration
	trustReadOnly bool
}

type serverRunner struct {
	policy       remoteToolPolicy
	sourceKey    string
	replaceTools func(source string, items []tools.Tool)
	session      *sdkmcp.ClientSession
	refreshCh    chan struct{}
}

// Open 按配置并发连接所有已启用的 MCP Server，拉取初始工具并经 replaceTools 按来源整槽注册，同时监听 list_changed 与断连事件。
// 单个 Server 启动失败仅记告警日志跳过，不阻断整体启动；外层 ctx 取消时立即清理已建连接并返回 ctx.Err()。
func Open(
	ctx context.Context,
	cfg config.MCPConfig,
	proxy config.Proxy,
	replaceTools func(source string, items []tools.Tool),
) (*Manager, error) {
	runCtx, cancel := context.WithCancel(context.Background())
	mgr := &Manager{
		ctx:    runCtx,
		cancel: cancel,
	}

	enabled := make([]config.MCPServerConfig, 0, len(cfg.Servers))
	needHTTP := false
	for _, server := range cfg.Servers {
		if !server.Enabled {
			continue
		}
		enabled = append(enabled, server)
		if server.Transport == config.MCPTransportStreamableHTTP {
			needHTTP = true
		}
	}
	if len(enabled) == 0 {
		return mgr, nil
	}
	if needHTTP {
		mgr.transport = newMCPHTTPTransport(proxy)
	}

	var connectWG sync.WaitGroup
	for _, serverCfg := range enabled {
		connectWG.Go(func() {
			runner, err := mgr.connectServer(ctx, serverCfg, replaceTools)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn(
						"mcp server startup failed; skipping server",
						"server", serverCfg.Name,
						"transport", serverCfg.Transport,
						"error", err,
					)
				}
				return
			}
			mgr.registerRunner(runner)
		})
	}
	connectWG.Wait()

	if err := ctx.Err(); err != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), connectTimeout)
		_ = mgr.Close(closeCtx)
		closeCancel()
		return nil, err
	}
	return mgr, nil
}

// Close 停止全部后台刷新并优雅关闭所有 MCP 会话、子进程与 HTTP 连接池；幂等且并发安全。
func (m *Manager) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		m.cancel()

		m.mu.Lock()
		runners := m.runners
		m.runners = nil
		m.mu.Unlock()

		var (
			errMu sync.Mutex
			errs  []error
		)
		var closeWG sync.WaitGroup
		for _, runner := range runners {
			closeWG.Go(func() {
				if err := runner.session.Close(); err != nil {
					errMu.Lock()
					errs = append(errs, fmt.Errorf("close mcp server %q: %w", runner.policy.serverName, err))
					errMu.Unlock()
				}
				runner.replaceTools(runner.sourceKey, nil)
			})
		}

		done := make(chan struct{})
		go func() {
			closeWG.Wait()
			m.wg.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-ctx.Done():
			errMu.Lock()
			errs = append(errs, fmt.Errorf("wait mcp shutdown: %w", ctx.Err()))
			errMu.Unlock()
		}

		if m.transport != nil {
			m.transport.CloseIdleConnections()
		}
		errMu.Lock()
		m.closeErr = errors.Join(errs...)
		errMu.Unlock()
	})
	return m.closeErr
}

func (m *Manager) registerRunner(runner *serverRunner) {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		_ = runner.session.Close()
		runner.replaceTools(runner.sourceKey, nil)
		return
	}
	m.runners = append(m.runners, runner)
	m.mu.Unlock()

	m.wg.Go(func() {
		m.watchServer(runner)
	})
}

func (m *Manager) connectServer(
	ctx context.Context,
	cfg config.MCPServerConfig,
	replaceTools func(source string, items []tools.Tool),
) (*serverRunner, error) {
	connCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	refreshCh := make(chan struct{}, 1)
	client := sdkmcp.NewClient(
		&sdkmcp.Implementation{
			Name:    clientImplementationName,
			Version: clientImplementationVersion,
		},
		&sdkmcp.ClientOptions{
			Capabilities: &sdkmcp.ClientCapabilities{},
			ToolListChangedHandler: func(context.Context, *sdkmcp.ToolListChangedRequest) {
				select {
				case refreshCh <- struct{}{}:
				default:
				}
			},
		},
	)

	transport := m.buildTransport(cfg)
	session, err := client.Connect(connCtx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connect mcp server %q: %w", cfg.Name, err)
	}

	policy := remoteToolPolicy{
		serverName:    cfg.Name,
		timeout:       cfg.Timeout,
		trustReadOnly: cfg.TrustReadOnly,
	}
	toolList, err := fetchServerTools(connCtx, session, policy)
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("list tools from mcp server %q: %w", cfg.Name, err)
	}

	sourceKey := externalToolSourcePrefix + cfg.Name
	replaceTools(sourceKey, toolList)
	slog.Info(
		"mcp server connected",
		"server", cfg.Name,
		"transport", cfg.Transport,
		"tools", len(toolList),
	)

	return &serverRunner{
		policy:       policy,
		sourceKey:    sourceKey,
		replaceTools: replaceTools,
		session:      session,
		refreshCh:    refreshCh,
	}, nil
}

// watchServer 在单协程内串行处理单 MCP Server 的 list_changed 整槽替换与断连清槽，避免刷新与断连交错回写。
func (m *Manager) watchServer(runner *serverRunner) {
	var waitErr error
	waitDone := make(chan struct{})
	go func() {
		waitErr = runner.session.Wait()
		close(waitDone)
	}()

	for {
		select {
		case <-waitDone:
			runner.replaceTools(runner.sourceKey, nil)
			if m.ctx.Err() == nil {
				slog.Warn("mcp server disconnected; cleared tools", "server", runner.policy.serverName, "error", waitErr)
			}
			return

		case <-runner.refreshCh:
			if m.ctx.Err() != nil {
				continue
			}
			refreshCtx, cancel := context.WithTimeout(m.ctx, refreshTimeout)
			updated, err := fetchServerTools(refreshCtx, runner.session, runner.policy)
			cancel()
			if err != nil {
				if m.ctx.Err() == nil {
					slog.Warn(
						"mcp server tools refresh failed; keeping previous snapshot",
						"server", runner.policy.serverName,
						"error", err,
					)
				}
				continue
			}
			select {
			case <-m.ctx.Done():
				continue
			case <-waitDone:
				continue
			default:
			}
			runner.replaceTools(runner.sourceKey, updated)
			slog.Info("mcp server tools refreshed", "server", runner.policy.serverName, "tools", len(updated))
		}
	}
}

func (m *Manager) buildTransport(cfg config.MCPServerConfig) sdkmcp.Transport {
	switch cfg.Transport {
	case config.MCPTransportStreamableHTTP:
		var rt http.RoundTripper = m.transport
		if len(cfg.Headers) > 0 {
			rt = staticHeaderTransport{
				base:    rt,
				headers: maps.Clone(cfg.Headers),
			}
		}
		return &sdkmcp.StreamableClientTransport{
			Endpoint:   cfg.URL,
			HTTPClient: &http.Client{Transport: rt},
		}
	default:
		cmd := exec.Command(cfg.Command, cfg.Args...)
		if cfg.WorkDir != "" {
			cmd.Dir = cfg.WorkDir
		}
		if len(cfg.Env) > 0 {
			cmd.Env = mergeProcessEnv(os.Environ(), cfg.Env)
		}
		cmd.Stderr = newStderrLogWriter(cfg.Name)
		return &sdkmcp.CommandTransport{
			Command:           cmd,
			TerminateDuration: stdioTerminateDuration,
		}
	}
}

func fetchServerTools(
	ctx context.Context,
	session *sdkmcp.ClientSession,
	policy remoteToolPolicy,
) ([]tools.Tool, error) {
	var adapted []tools.Tool
	for remote, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if remote == nil || strings.TrimSpace(remote.Name) == "" {
			continue
		}
		adapted = append(adapted, newRemoteTool(policy, session, remote))
	}
	return adapted, nil
}

func newMCPHTTPTransport(proxy config.Proxy) *http.Transport {
	dialer := net.Dialer{
		Timeout:   httpDialTimeout,
		KeepAlive: httpKeepAlive,
	}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     httpIdleConnTimeout,
		TLSHandshakeTimeout: httpDialTimeout,
	}
	switch proxy.Mode {
	case config.ProxyModeDirect:
		transport.Proxy = nil
	case config.ProxyModeExplicit:
		transport.Proxy = http.ProxyURL(proxy.URL)
	default:
		transport.Proxy = http.ProxyFromEnvironment
	}
	return transport
}

type staticHeaderTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t staticHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	for key, value := range t.headers {
		if cloned.Header.Get(key) == "" {
			cloned.Header.Set(key, value)
		}
	}
	return t.base.RoundTrip(cloned)
}

func mergeProcessEnv(base []string, overrides map[string]string) []string {
	type envEntry struct {
		key   string
		value string
	}
	normalizeKey := func(k string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(k)
		}
		return k
	}
	envMap := make(map[string]envEntry, len(base)+len(overrides))
	for _, item := range base {
		if key, value, ok := strings.Cut(item, "="); ok {
			envMap[normalizeKey(key)] = envEntry{key: key, value: value}
		}
	}
	for key, value := range overrides {
		envMap[normalizeKey(key)] = envEntry{key: key, value: value}
	}
	keys := make([]string, 0, len(envMap))
	for norm := range envMap {
		keys = append(keys, norm)
	}
	slices.Sort(keys)
	merged := make([]string, 0, len(keys))
	for _, norm := range keys {
		entry := envMap[norm]
		merged = append(merged, entry.key+"="+entry.value)
	}
	return merged
}

// stderrLogWriter 将 stdio MCP 子进程的 stderr 按行导向结构化诊断日志，避免直接输出污染终端通道。
type stderrLogWriter struct {
	server string
	buf    bytes.Buffer
}

func newStderrLogWriter(server string) io.Writer {
	return &stderrLogWriter{server: server}
}

func (w *stderrLogWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		idx := bytes.IndexByte(p, '\n')
		if idx < 0 {
			w.appendBounded(p)
			break
		}
		w.appendBounded(p[:idx])
		w.flushLine()
		p = p[idx+1:]
	}
	return total, nil
}

func (w *stderrLogWriter) appendBounded(chunk []byte) {
	remain := maxStderrLogLineBytes - w.buf.Len()
	if remain <= 0 {
		return
	}
	if len(chunk) > remain {
		chunk = chunk[:remain]
	}
	_, _ = w.buf.Write(chunk)
}

func (w *stderrLogWriter) flushLine() {
	line := strings.TrimSpace(w.buf.String())
	w.buf.Reset()
	if line != "" {
		slog.Debug("mcp server stderr", "server", w.server, "line", line)
	}
}
