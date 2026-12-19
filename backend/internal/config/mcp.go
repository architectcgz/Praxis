package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

// MCPTransport 表示标准 MCP Server 使用的传输协议。
type MCPTransport string

const (
	MCPTransportStdio          MCPTransport = "stdio"
	MCPTransportStreamableHTTP MCPTransport = "streamable_http"
)

const (
	defaultMCPCallTimeoutSeconds = 60
	minMCPCallTimeoutSeconds     = 1
	maxMCPCallTimeoutSeconds     = 600
	maxMCPServerNameLen          = 64
)

// MCPConfig 保存 config/mcp.json 中加载校验完成的只读 MCP Server 配置列表（按名称升序冻结）。
type MCPConfig struct {
	Servers []MCPServerConfig
}

// MCPServerConfig 描述单个标准 MCP Server 的传输参数、超时与只读注解信任策略。
type MCPServerConfig struct {
	Name          string
	Enabled       bool
	Transport     MCPTransport
	Command       string
	Args          []string
	Env           map[string]string
	WorkDir       string
	URL           string
	Headers       map[string]string
	Timeout       time.Duration
	TrustReadOnly bool
}

type mcpDocumentFile struct {
	MCPServers map[string]json.RawMessage `json:"mcpServers"`
}

type mcpServerFile struct {
	Enabled        *bool             `json:"enabled,omitempty"`
	Transport      string            `json:"transport,omitempty"`
	Type           string            `json:"type,omitempty"`
	Command        string            `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	WorkDir        string            `json:"workDir,omitempty"`
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	TimeoutSeconds *int              `json:"timeoutSeconds,omitempty"`
	TrustReadOnly  bool              `json:"trustReadOnly,omitempty"`
}

func parseMCPConfig(doc mcpDocumentFile) (MCPConfig, *configFieldError) {
	rawServers := doc.MCPServers
	if len(rawServers) == 0 {
		return MCPConfig{}, nil
	}

	rawNames := make([]string, 0, len(rawServers))
	for name := range rawServers {
		rawNames = append(rawNames, name)
	}
	slices.Sort(rawNames)

	seenNames := make(map[string]struct{}, len(rawNames))
	servers := make([]MCPServerConfig, 0, len(rawNames))
	for _, rawName := range rawNames {
		name, fieldErr := normalizeMCPServerName(rawName)
		if fieldErr != nil {
			return MCPConfig{}, fieldErr
		}
		if _, duplicate := seenNames[name]; duplicate {
			return MCPConfig{}, invalidField(
				"mcpServers",
				"duplicate",
				fmt.Errorf("mcp config: duplicate server name %q", name),
			)
		}
		seenNames[name] = struct{}{}

		trimmed := bytes.TrimSpace(rawServers[rawName])
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return MCPConfig{}, invalidField(
				"mcpServers",
				"invalid_type",
				fmt.Errorf("mcp config: server %q must be a JSON object", name),
			)
		}
		var entry mcpServerFile
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return MCPConfig{}, invalidField(
				"mcpServers",
				"invalid_type",
				fmt.Errorf("mcp config: server %q has unexpected JSON type: %w", name, err),
			)
		}

		parsed, fieldErr := parseMCPServerEntry(name, entry)
		if fieldErr != nil {
			return MCPConfig{}, fieldErr
		}
		servers = append(servers, parsed)
	}

	slices.SortFunc(servers, func(left, right MCPServerConfig) int {
		return cmp.Compare(left.Name, right.Name)
	})
	return MCPConfig{Servers: servers}, nil
}

func normalizeMCPServerName(raw string) (string, *configFieldError) {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > maxMCPServerNameLen {
		return "", invalidField(
			"mcpServers",
			"invalid",
			errors.New("mcp server name must be non-empty and <= 64 bytes"),
		)
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return "", invalidField(
			"mcpServers",
			"invalid",
			fmt.Errorf("mcp server name %q must not contain control characters", name),
		)
	}
	return name, nil
}

func parseMCPServerEntry(name string, entry mcpServerFile) (MCPServerConfig, *configFieldError) {
	// 已禁用的条目跳过内部语义校验，避免调试中的半成品草稿阻断应用启动。
	if entry.Enabled != nil && !*entry.Enabled {
		return MCPServerConfig{
			Name:    name,
			Enabled: false,
		}, nil
	}

	timeout := time.Duration(defaultMCPCallTimeoutSeconds) * time.Second
	if entry.TimeoutSeconds != nil && *entry.TimeoutSeconds != 0 {
		if *entry.TimeoutSeconds < minMCPCallTimeoutSeconds || *entry.TimeoutSeconds > maxMCPCallTimeoutSeconds {
			return MCPServerConfig{}, invalidField(
				"mcpServers.timeoutSeconds",
				"out_of_range",
				fmt.Errorf(
					"mcp server %q timeoutSeconds must be 0 (default) or between %d and %d",
					name,
					minMCPCallTimeoutSeconds,
					maxMCPCallTimeoutSeconds,
				),
			)
		}
		timeout = time.Duration(*entry.TimeoutSeconds) * time.Second
	}

	transport, fieldErr := resolveMCPTransport(name, entry)
	if fieldErr != nil {
		return MCPServerConfig{}, fieldErr
	}

	cfg := MCPServerConfig{
		Name:          name,
		Enabled:       true,
		Transport:     transport,
		Timeout:       timeout,
		TrustReadOnly: entry.TrustReadOnly,
	}

	switch transport {
	case MCPTransportStdio:
		if fieldErr := validateStdioServer(name, entry, &cfg); fieldErr != nil {
			return MCPServerConfig{}, fieldErr
		}
	case MCPTransportStreamableHTTP:
		if fieldErr := validateHTTPServer(name, entry, &cfg); fieldErr != nil {
			return MCPServerConfig{}, fieldErr
		}
	}
	return cfg, nil
}

func resolveMCPTransport(name string, entry mcpServerFile) (MCPTransport, *configFieldError) {
	raw := strings.TrimSpace(entry.Transport)
	if raw == "" {
		raw = strings.TrimSpace(entry.Type)
	}
	if raw == "" {
		hasCommand := strings.TrimSpace(entry.Command) != ""
		hasURL := strings.TrimSpace(entry.URL) != ""
		switch {
		case hasCommand && !hasURL:
			return MCPTransportStdio, nil
		case hasURL && !hasCommand:
			return MCPTransportStreamableHTTP, nil
		default:
			return "", invalidField(
				"mcpServers.transport",
				"invalid",
				fmt.Errorf("mcp server %q must specify either command (stdio) or url (streamable_http)", name),
			)
		}
	}
	switch strings.ToLower(raw) {
	case string(MCPTransportStdio):
		return MCPTransportStdio, nil
	case string(MCPTransportStreamableHTTP), "streamable-http", "http":
		return MCPTransportStreamableHTTP, nil
	default:
		return "", invalidField(
			"mcpServers.transport",
			"invalid",
			fmt.Errorf("mcp server %q has unsupported transport %q (expected stdio or streamable_http/http)", name, raw),
		)
	}
}

func validateStdioServer(name string, entry mcpServerFile, dst *MCPServerConfig) *configFieldError {
	cmd := strings.TrimSpace(entry.Command)
	if cmd == "" {
		return invalidField(
			"mcpServers.command",
			"required",
			fmt.Errorf("mcp stdio server %q requires command", name),
		)
	}
	if strings.ContainsFunc(cmd, unicode.IsControl) {
		return invalidField(
			"mcpServers.command",
			"invalid",
			fmt.Errorf("mcp stdio server %q command must not contain control characters", name),
		)
	}
	for _, arg := range entry.Args {
		if strings.ContainsRune(arg, '\x00') {
			return invalidField(
				"mcpServers.args",
				"invalid",
				fmt.Errorf("mcp stdio server %q args must not contain NUL bytes", name),
			)
		}
	}
	for envKey, envVal := range entry.Env {
		if envKey == "" || strings.ContainsRune(envKey, '=') || strings.ContainsFunc(envKey, unicode.IsControl) {
			return invalidField(
				"mcpServers.env",
				"invalid",
				fmt.Errorf("mcp stdio server %q contains an invalid env variable name", name),
			)
		}
		if strings.ContainsRune(envVal, '\x00') {
			return invalidField(
				"mcpServers.env",
				"invalid",
				fmt.Errorf("mcp stdio server %q env variable %q must not contain NUL bytes", name, envKey),
			)
		}
	}

	if workDir := strings.TrimSpace(entry.WorkDir); workDir != "" {
		if strings.ContainsFunc(workDir, unicode.IsControl) {
			return invalidField(
				"mcpServers.workDir",
				"invalid",
				fmt.Errorf("mcp stdio server %q workDir must not contain control characters", name),
			)
		}
		dst.WorkDir = filepath.Clean(filepath.FromSlash(strings.ReplaceAll(workDir, "\\", "/")))
	}

	dst.Command = cmd
	dst.Args = slices.Clone(entry.Args)
	if len(entry.Env) > 0 {
		dst.Env = maps.Clone(entry.Env)
	}
	return nil
}

func validateHTTPServer(name string, entry mcpServerFile, dst *MCPServerConfig) *configFieldError {
	endpoint := strings.TrimSpace(entry.URL)
	if endpoint == "" {
		return invalidField(
			"mcpServers.url",
			"required",
			fmt.Errorf("mcp streamable_http server %q requires url", name),
		)
	}
	if strings.ContainsFunc(endpoint, unicode.IsControl) {
		return invalidField(
			"mcpServers.url",
			"invalid_url",
			fmt.Errorf("mcp streamable_http server %q url must not contain control characters", name),
		)
	}
	parsed, err := url.Parse(endpoint)
	if err != nil ||
		strings.ContainsRune(endpoint, '#') ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		// URL 可能含 query 鉴权令牌或凭据，错误根因严禁回显原始 URL。
		return invalidField(
			"mcpServers.url",
			"invalid_url",
			fmt.Errorf("mcp streamable_http server %q url must be an absolute http/https URL without fragment", name),
		)
	}
	for headerKey, headerVal := range entry.Headers {
		if !validHTTPHeaderName(headerKey) {
			return invalidField(
				"mcpServers.headers",
				"invalid",
				fmt.Errorf("mcp streamable_http server %q contains an invalid HTTP header name", name),
			)
		}
		if strings.ContainsAny(headerVal, "\r\n\x00") {
			return invalidField(
				"mcpServers.headers",
				"invalid",
				fmt.Errorf("mcp streamable_http server %q header %q contains invalid control characters", name, headerKey),
			)
		}
	}
	dst.URL = endpoint
	if len(entry.Headers) > 0 {
		dst.Headers = maps.Clone(entry.Headers)
	}
	return nil
}

func validHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= 0x20 || c >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", rune(c)) {
			return false
		}
	}
	return true
}
