// Package mcp 提供 7x24 非阻塞自愈式 MCP 客户端监督器、热重载管理与安全远程工具适配。
package mcp

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/provider"
	"praxis/internal/toolcore"
)

const (
	clientImplementationName    = "praxis"
	clientImplementationVersion = "2.0.0"

	startupGraceTimeout      = 2 * time.Second
	connectTimeout           = 15 * time.Second
	refreshTimeout           = 15 * time.Second
	stdioTerminateDuration   = 5 * time.Second
	initialBackoff           = 2 * time.Second
	maxBackoff               = 60 * time.Second
	healthyResetDuration     = 60 * time.Second
	maxStderrLogLineBytes    = 4096
	externalToolSourcePrefix = "mcp:"
)

// ServerState 表示单个 MCP Server 监督器的实时连接状态。
type ServerState string

const (
	StateDisabled     ServerState = "disabled"
	StateConnecting   ServerState = "connecting"
	StateConnected    ServerState = "connected"
	StateDisconnected ServerState = "disconnected"
)

// ServerStatus 描述单个已配置 MCP Server 的可观测健康快照，供 /mcp 状态指令消费。
type ServerStatus struct {
	Name        string      `json:"name"`
	Transport   string      `json:"transport"`
	State       ServerState `json:"state"`
	ToolCount   int         `json:"toolCount"`
	LastError   string      `json:"lastError,omitempty"`
	ConnectedAt time.Time   `json:"connectedAt,omitzero"`
	NextRetryAt time.Time   `json:"nextRetryAt,omitzero"`
	Attempt     int         `json:"attempt,omitempty"`
}

// Manager 管理全部 MCP Server 的独立自愈监督协程、按槽位工具替换与运行时热重载。
type Manager struct {
	proxy        provider.Proxy
	transport    *http.Transport
	replaceTools func(source string, items []toolcore.Tool)

	mu          sync.Mutex
	closed      bool
	supervisors map[string]*serverSupervisor
	disabled    map[string]config.MCPServerConfig
}

type serverSupervisor struct {
	cfg          config.MCPServerConfig
	sourceKey    string
	transport    *http.Transport
	replaceTools func(source string, items []toolcore.Tool)

	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	firstResult chan struct{}
	firstOnce   sync.Once
	reconnectCh chan struct{}

	mu      sync.Mutex
	session *sdkmcp.ClientSession
	status  ServerStatus
}

// NewManager 构造 7x24 MCP 客户端管理器，复用 provider.NewHTTPTransport 网络传输层。
func NewManager(
	proxy provider.Proxy,
	replaceTools func(source string, items []toolcore.Tool),
) *Manager {
	if replaceTools == nil {
		replaceTools = func(string, []toolcore.Tool) {}
	}
	return &Manager{
		proxy:        proxy,
		transport:    provider.NewHTTPTransport(proxy),
		replaceTools: replaceTools,
		supervisors:  make(map[string]*serverSupervisor),
		disabled:     make(map[string]config.MCPServerConfig),
	}
}

// Start 为所有已启用的 MCP Server 启动独立后台监督协程，并等待最多 2 秒启动宽限期以就绪快速本地服务。
// 远程或故障服务不会阻塞守护进程启动，会在后台按指数退避自动重连恢复。
func (m *Manager) Start(ctx context.Context, servers []config.MCPServerConfig) error {
	return m.Reload(ctx, servers)
}

// Reload 将运行中的 MCP 监督器平滑对齐到新配置：保留未变更服务、重启变更服务、清理移除/禁用服务。
func (m *Manager) Reload(ctx context.Context, servers []config.MCPServerConfig) error {
	if err := ctx.Err(); err != nil {
		return core.WrapError(core.ErrorKindOf(err), "", err)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return core.NewError(
			core.ErrInvalidInput,
			"MCP 管理器已关闭。",
			errors.New("mcp manager is closed"),
		)
	}

	desiredEnabled := make(map[string]config.MCPServerConfig, len(servers))
	desiredDisabled := make(map[string]config.MCPServerConfig)
	for _, srv := range servers {
		if srv.Enabled {
			desiredEnabled[srv.Name] = srv
		} else {
			desiredDisabled[srv.Name] = srv
		}
	}

	var toStop []*serverSupervisor
	for name, sup := range m.supervisors {
		nextCfg, keep := desiredEnabled[name]
		if !keep || !serverConfigEqual(sup.cfg, nextCfg) {
			toStop = append(toStop, sup)
			delete(m.supervisors, name)
		}
	}

	var newlyStarted []*serverSupervisor
	for name, cfg := range desiredEnabled {
		if _, exists := m.supervisors[name]; exists {
			continue
		}
		sup := m.launchSupervisor(cfg)
		m.supervisors[name] = sup
		newlyStarted = append(newlyStarted, sup)
	}
	m.disabled = desiredDisabled
	m.mu.Unlock()

	for _, sup := range toStop {
		sup.stop(ctx)
	}
	waitStartupGrace(ctx, newlyStarted, startupGraceTimeout)
	return nil
}

// Reconnect 触发指定 MCP Server 立即重连（已连接则主动重建，退避等待中则立即唤醒并重置退避）。
func (m *Manager) Reconnect(name string) error {
	trimmed := strings.TrimSpace(name)
	m.mu.Lock()
	sup, ok := m.supervisors[trimmed]
	m.mu.Unlock()
	if !ok {
		return core.NewError(
			core.ErrNotFound,
			fmt.Sprintf("未找到已启用的 MCP 服务 %q。", trimmed),
			fmt.Errorf("enabled mcp server %q not found", trimmed),
		)
	}
	sup.triggerReconnect()
	return nil
}

// Status 返回所有已配置 MCP Server 的确定性升序状态快照。
func (m *Manager) Status() []ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	statuses := make([]ServerStatus, 0, len(m.supervisors)+len(m.disabled))
	for _, sup := range m.supervisors {
		statuses = append(statuses, sup.snapshotStatus())
	}
	for _, cfg := range m.disabled {
		statuses = append(statuses, ServerStatus{
			Name:      cfg.Name,
			Transport: string(cfg.Transport),
			State:     StateDisabled,
		})
	}
	m.mu.Unlock()

	slices.SortFunc(statuses, func(a, b ServerStatus) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return statuses
}

// ConnectedServers 返回当前处于 Connected 状态的 MCP Server 名称升序列表，供技能依赖过滤使用。
func (m *Manager) ConnectedServers() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	names := make([]string, 0, len(m.supervisors))
	for name, sup := range m.supervisors {
		if sup.snapshotStatus().State == StateConnected {
			names = append(names, name)
		}
	}
	m.mu.Unlock()
	slices.Sort(names)
	return names
}

// Close 停止全部 MCP 监督协程、清空工具槽位并释放底层连接池；幂等且并发安全。
func (m *Manager) Close(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	toStop := make([]*serverSupervisor, 0, len(m.supervisors))
	for _, sup := range m.supervisors {
		toStop = append(toStop, sup)
	}
	clear(m.supervisors)
	clear(m.disabled)
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, sup := range toStop {
		wg.Go(func() {
			sup.stop(ctx)
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	var closeErr error
	select {
	case <-done:
	case <-ctx.Done():
		closeErr = fmt.Errorf("wait mcp manager close: %w", ctx.Err())
	}
	if m.transport != nil {
		m.transport.CloseIdleConnections()
	}
	return closeErr
}

func (m *Manager) launchSupervisor(cfg config.MCPServerConfig) *serverSupervisor {
	supCtx, cancel := context.WithCancel(context.Background())
	sup := &serverSupervisor{
		cfg:          cfg,
		sourceKey:    externalToolSourcePrefix + cfg.Name,
		transport:    m.transport,
		replaceTools: m.replaceTools,
		ctx:          supCtx,
		cancel:       cancel,
		done:         make(chan struct{}),
		firstResult:  make(chan struct{}),
		reconnectCh:  make(chan struct{}, 1),
		status: ServerStatus{
			Name:      cfg.Name,
			Transport: string(cfg.Transport),
			State:     StateConnecting,
		},
	}
	go sup.run()
	return sup
}

func (s *serverSupervisor) markFirstResult() {
	s.firstOnce.Do(func() {
		close(s.firstResult)
	})
}

func (s *serverSupervisor) stop(ctx context.Context) {
	s.cancel()
	s.closeActiveSession()
	select {
	case <-s.done:
	case <-ctx.Done():
	}
}

func (s *serverSupervisor) triggerReconnect() {
	s.closeActiveSession()
	select {
	case s.reconnectCh <- struct{}{}:
	default:
	}
}

func (s *serverSupervisor) closeActiveSession() {
	s.mu.Lock()
	session := s.session
	s.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
}

func (s *serverSupervisor) snapshotStatus() ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *serverSupervisor) updateStatus(fn func(*ServerStatus)) {
	s.mu.Lock()
	fn(&s.status)
	s.mu.Unlock()
}

// run 在单个监督协程内串行执行连接、list_changed 刷新、断连清槽与指数退避重连，彻底消除并发竞态。
func (s *serverSupervisor) run() {
	defer close(s.done)
	defer s.markFirstResult()
	defer s.replaceTools(s.sourceKey, nil)

	backoff := initialBackoff
	attempt := 0

	for {
		if s.ctx.Err() != nil {
			return
		}
		attempt++
		s.updateStatus(func(st *ServerStatus) {
			st.State = StateConnecting
			st.Attempt = attempt
			st.NextRetryAt = time.Time{}
		})

		session, refreshCh, toolList, err := s.connectOnce()
		s.markFirstResult()
		if err != nil {
			s.replaceTools(s.sourceKey, nil)
			if s.ctx.Err() != nil {
				return
			}
			waitDelay := jitterDuration(backoff)
			s.updateStatus(func(st *ServerStatus) {
				st.State = StateDisconnected
				st.ToolCount = 0
				st.LastError = err.Error()
				st.NextRetryAt = time.Now().UTC().Add(waitDelay)
			})
			slog.Warn(
				"mcp server connect failed; backing off",
				"server", s.cfg.Name,
				"attempt", attempt,
				"retryIn", waitDelay.Round(time.Millisecond),
				"error", err,
			)
			if s.sleepBackoff(waitDelay) {
				backoff = initialBackoff
				attempt = 0
				continue
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		connectedAt := time.Now().UTC()
		s.mu.Lock()
		s.session = session
		s.status = ServerStatus{
			Name:        s.cfg.Name,
			Transport:   string(s.cfg.Transport),
			State:       StateConnected,
			ToolCount:   len(toolList),
			ConnectedAt: connectedAt,
		}
		s.mu.Unlock()

		s.replaceTools(s.sourceKey, toolList)
		slog.Info(
			"mcp server connected",
			"server", s.cfg.Name,
			"transport", string(s.cfg.Transport),
			"tools", len(toolList),
		)

		manualReconnect, waitErr := s.watchConnected(session, refreshCh)

		s.mu.Lock()
		if s.session == session {
			s.session = nil
		}
		s.mu.Unlock()
		_ = session.Close()
		s.replaceTools(s.sourceKey, nil)

		if s.ctx.Err() != nil {
			return
		}

		uptime := time.Since(connectedAt)
		if uptime >= healthyResetDuration || manualReconnect {
			backoff = initialBackoff
			attempt = 0
		}

		if manualReconnect {
			slog.Info("mcp server manual reconnect requested", "server", s.cfg.Name)
			continue
		}

		waitDelay := jitterDuration(backoff)
		errText := ""
		if waitErr != nil {
			errText = waitErr.Error()
		}
		s.updateStatus(func(st *ServerStatus) {
			st.State = StateDisconnected
			st.ToolCount = 0
			st.LastError = errText
			st.NextRetryAt = time.Now().UTC().Add(waitDelay)
		})
		slog.Warn(
			"mcp server disconnected; scheduled reconnect",
			"server", s.cfg.Name,
			"uptime", uptime.Round(time.Second),
			"retryIn", waitDelay.Round(time.Millisecond),
			"error", waitErr,
		)
		if s.sleepBackoff(waitDelay) {
			backoff = initialBackoff
			attempt = 0
			continue
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *serverSupervisor) connectOnce() (
	*sdkmcp.ClientSession,
	chan struct{},
	[]toolcore.Tool,
	error,
) {
	connCtx, cancel := context.WithTimeout(s.ctx, connectTimeout)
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

	transport := s.buildTransport()
	session, err := client.Connect(connCtx, transport, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connect mcp server %q: %w", s.cfg.Name, err)
	}

	policy := newRemoteToolPolicy(s.cfg)
	toolList, err := fetchServerTools(connCtx, session, policy)
	if err != nil {
		_ = session.Close()
		return nil, nil, nil, fmt.Errorf("list tools from mcp server %q: %w", s.cfg.Name, err)
	}
	return session, refreshCh, toolList, nil
}

func (s *serverSupervisor) watchConnected(
	session *sdkmcp.ClientSession,
	refreshCh <-chan struct{},
) (manualReconnect bool, waitErr error) {
	waitDone := make(chan struct{})
	go func() {
		waitErr = session.Wait()
		close(waitDone)
	}()

	policy := newRemoteToolPolicy(s.cfg)
	for {
		select {
		case <-s.ctx.Done():
			_ = session.Close()
			<-waitDone
			return false, s.ctx.Err()

		case <-s.reconnectCh:
			_ = session.Close()
			<-waitDone
			return true, nil

		case <-waitDone:
			select {
			case <-s.reconnectCh:
				return true, waitErr
			default:
				return false, waitErr
			}

		case <-refreshCh:
			if s.ctx.Err() != nil {
				continue
			}
			refreshCtx, cancel := context.WithTimeout(s.ctx, refreshTimeout)
			updated, err := fetchServerTools(refreshCtx, session, policy)
			cancel()
			if err != nil {
				if s.ctx.Err() == nil {
					slog.Warn(
						"mcp server tools refresh failed; keeping previous snapshot",
						"server", s.cfg.Name,
						"error", err,
					)
				}
				continue
			}
			select {
			case <-s.ctx.Done():
				continue
			case <-waitDone:
				continue
			default:
			}
			s.replaceTools(s.sourceKey, updated)
			s.updateStatus(func(st *ServerStatus) {
				st.ToolCount = len(updated)
			})
			slog.Info("mcp server tools refreshed", "server", s.cfg.Name, "tools", len(updated))
		}
	}
}

func (s *serverSupervisor) sleepBackoff(delay time.Duration) (manualTriggered bool) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return false
	case <-s.reconnectCh:
		return true
	case <-timer.C:
		return false
	}
}

func (s *serverSupervisor) buildTransport() sdkmcp.Transport {
	switch s.cfg.Transport {
	case config.MCPTransportStreamableHTTP:
		var rt http.RoundTripper = s.transport
		if len(s.cfg.Headers) > 0 {
			rt = staticHeaderTransport{
				base:    rt,
				headers: maps.Clone(s.cfg.Headers),
			}
		}
		return &sdkmcp.StreamableClientTransport{
			Endpoint:   s.cfg.URL,
			HTTPClient: &http.Client{Transport: rt},
		}
	default:
		proc := exec.Command(s.cfg.Executable, s.cfg.Args...)
		if s.cfg.WorkDir != "" {
			proc.Dir = s.cfg.WorkDir
		}
		if len(s.cfg.Env) > 0 {
			proc.Env = mergeProcessEnv(os.Environ(), s.cfg.Env)
		}
		proc.Stderr = newStderrLogWriter(s.cfg.Name)
		return &sdkmcp.CommandTransport{
			Command:           proc,
			TerminateDuration: stdioTerminateDuration,
		}
	}
}

func waitStartupGrace(ctx context.Context, sups []*serverSupervisor, grace time.Duration) {
	if len(sups) == 0 || grace <= 0 {
		return
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()

	allDone := make(chan struct{})
	go func() {
		for _, sup := range sups {
			select {
			case <-sup.firstResult:
			case <-ctx.Done():
				return
			}
		}
		close(allDone)
	}()

	select {
	case <-allDone:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func jitterDuration(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(base) * factor)
}

func serverConfigEqual(a, b config.MCPServerConfig) bool {
	return a.Name == b.Name &&
		a.Enabled == b.Enabled &&
		a.Transport == b.Transport &&
		a.Executable == b.Executable &&
		a.WorkDir == b.WorkDir &&
		a.URL == b.URL &&
		a.Timeout == b.Timeout &&
		a.TrustReadOnly == b.TrustReadOnly &&
		slices.Equal(a.Args, b.Args) &&
		slices.Equal(a.AllowTools, b.AllowTools) &&
		slices.Equal(a.DenyTools, b.DenyTools) &&
		maps.Equal(a.Env, b.Env) &&
		maps.Equal(a.Headers, b.Headers)
}

func fetchServerTools(
	ctx context.Context,
	session *sdkmcp.ClientSession,
	policy remoteToolPolicy,
) ([]toolcore.Tool, error) {
	var adapted []toolcore.Tool
	for remote, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if remote == nil || strings.TrimSpace(remote.Name) == "" {
			continue
		}
		modelName := formatModelToolName(policy.serverName, remote.Name)
		if !policy.allowsTool(remote.Name, modelName) {
			continue
		}
		adapted = append(adapted, newRemoteTool(policy, session, remote, modelName))
	}
	return adapted, nil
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
