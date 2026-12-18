package config

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/platform"
)

// ProxyMode 表示上游模型请求与外网访问的网络代理策略。
type ProxyMode string

const (
	ProxyModeEnvironment ProxyMode = "environment"
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeExplicit    ProxyMode = "explicit"
)

const (
	defaultHeartbeatIntervalMinutes = 60
	minHeartbeatIntervalMinutes     = 5
	maxHeartbeatIntervalMinutes     = 1440

	defaultHeartbeatMinIdleMinutes = 180
	minHeartbeatMinIdleMinutes     = 10
	maxHeartbeatMinIdleMinutes     = 10080

	defaultHeartbeatQuietHours = "23:00-08:30"
	defaultHeartbeatMaxPerDay  = 3
	maxHeartbeatPerDay         = 50
)

// Proxy 保存加载期已校验解析的网络代理策略；仅当 Mode 为 explicit 时 URL 非 nil。
type Proxy struct {
	Mode ProxyMode
	URL  *url.URL
}

// HeartbeatConfig 保存适度主动关怀心跳策略与免打扰配置。
type HeartbeatConfig struct {
	Enabled         bool
	IntervalMinutes int
	MinIdleMinutes  int
	QuietHours      string
	MaxPerDay       int
}

// ProactiveConfig 保存定时任务默认时区与主动关怀心跳配置。
type ProactiveConfig struct {
	Timezone  string
	Location  *time.Location
	Heartbeat HeartbeatConfig
}

// Settings 保存全进程共享运行期设置：默认审批模式、初始工作目录、代理与主动触达策略。
type Settings struct {
	ApprovalMode core.ApprovalMode
	WorkDir      string
	Proxy        Proxy
	Proactive    ProactiveConfig
}

type settingsFile struct {
	ApprovalMode core.ApprovalMode    `json:"approvalMode,omitempty"`
	WorkDir      string               `json:"workDir,omitempty"`
	ProxyMode    ProxyMode            `json:"proxyMode,omitempty"`
	ProxyURL     string               `json:"proxyUrl,omitempty"`
	Proactive    *proactiveConfigFile `json:"proactive,omitempty"`
}

type proactiveConfigFile struct {
	Timezone  string               `json:"timezone,omitempty"`
	Heartbeat *heartbeatConfigFile `json:"heartbeat,omitempty"`
}

type heartbeatConfigFile struct {
	Enabled         *bool  `json:"enabled,omitempty"`
	IntervalMinutes *int   `json:"intervalMinutes,omitempty"`
	MinIdleMinutes  *int   `json:"minIdleMinutes,omitempty"`
	QuietHours      *string `json:"quietHours,omitempty"`
	MaxPerDay       *int   `json:"maxPerDay,omitempty"`
}

// LoadSettings 只读加载并校验 settings.json。
func LoadSettings(ctx context.Context, root DataRoot) (Settings, error) {
	if err := ctx.Err(); err != nil {
		return Settings{}, err
	}
	data, err := readConfigFile(root.SettingsFile)
	if err != nil {
		return Settings{}, err
	}
	var raw settingsFile
	if err := decodeJSONObject(root.SettingsFile, data, &raw); err != nil {
		return Settings{}, err
	}

	approvalMode := raw.ApprovalMode
	if approvalMode == "" {
		approvalMode = core.ApprovalAsk
	} else if !approvalMode.Valid() {
		return Settings{}, invalidConfigError(
			root.SettingsFile,
			"approvalMode",
			"invalid",
			0,
			fmt.Errorf("settings approvalMode %q must be ask, auto, or bypass", raw.ApprovalMode),
		)
	}

	workDir, err := parseWorkDir(root.SettingsFile, raw.WorkDir)
	if err != nil {
		return Settings{}, err
	}

	proxy, err := parseProxy(root.SettingsFile, raw.ProxyMode, raw.ProxyURL)
	if err != nil {
		return Settings{}, err
	}

	proactive, err := parseProactive(root.SettingsFile, raw.Proactive)
	if err != nil {
		return Settings{}, err
	}

	return Settings{
		ApprovalMode: approvalMode,
		WorkDir:      workDir,
		Proxy:        proxy,
		Proactive:    proactive,
	}, nil
}

func parseWorkDir(path, raw string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", core.NewError(
			core.ErrApplicationStartupFailed,
			nil,
			fmt.Errorf("resolve default workDir: %w", err),
		)
	}
	if strings.TrimSpace(raw) == "" {
		return home, nil
	}
	normalized, err := platform.NormalizePath(home, raw)
	if err != nil {
		return "", invalidConfigError(
			path,
			"workDir",
			"invalid",
			0,
			fmt.Errorf("settings workDir is invalid: %w", err),
		)
	}
	return normalized, nil
}

func parseProactive(path string, raw *proactiveConfigFile) (ProactiveConfig, error) {
	cfg := ProactiveConfig{
		Timezone: "Local",
		Location: time.Local,
		Heartbeat: HeartbeatConfig{
			Enabled:         true,
			IntervalMinutes: defaultHeartbeatIntervalMinutes,
			MinIdleMinutes:  defaultHeartbeatMinIdleMinutes,
			QuietHours:      defaultHeartbeatQuietHours,
			MaxPerDay:       defaultHeartbeatMaxPerDay,
		},
	}
	if raw == nil {
		return cfg, nil
	}
	if tz := strings.TrimSpace(raw.Timezone); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return ProactiveConfig{}, invalidConfigError(
				path,
				"proactive.timezone",
				"invalid",
				0,
				fmt.Errorf("invalid timezone %q: %w", tz, err),
			)
		}
		cfg.Timezone = tz
		cfg.Location = loc
	}
	if raw.Heartbeat == nil {
		return cfg, nil
	}
	hb := raw.Heartbeat
	if hb.Enabled != nil {
		cfg.Heartbeat.Enabled = *hb.Enabled
	}
	if hb.IntervalMinutes != nil {
		if *hb.IntervalMinutes < minHeartbeatIntervalMinutes || *hb.IntervalMinutes > maxHeartbeatIntervalMinutes {
			return ProactiveConfig{}, invalidConfigError(
				path,
				"proactive.heartbeat.intervalMinutes",
				"out_of_range",
				0,
				fmt.Errorf("intervalMinutes must be between %d and %d", minHeartbeatIntervalMinutes, maxHeartbeatIntervalMinutes),
			)
		}
		cfg.Heartbeat.IntervalMinutes = *hb.IntervalMinutes
	}
	if hb.MinIdleMinutes != nil {
		if *hb.MinIdleMinutes < minHeartbeatMinIdleMinutes || *hb.MinIdleMinutes > maxHeartbeatMinIdleMinutes {
			return ProactiveConfig{}, invalidConfigError(
				path,
				"proactive.heartbeat.minIdleMinutes",
				"out_of_range",
				0,
				fmt.Errorf("minIdleMinutes must be between %d and %d", minHeartbeatMinIdleMinutes, maxHeartbeatMinIdleMinutes),
			)
		}
		cfg.Heartbeat.MinIdleMinutes = *hb.MinIdleMinutes
	}
	if hb.QuietHours != nil {
		window := strings.TrimSpace(*hb.QuietHours)
		if window != "" && !validQuietHours(window) {
			return ProactiveConfig{}, invalidConfigError(
				path,
				"proactive.heartbeat.quietHours",
				"invalid",
				0,
				fmt.Errorf("quietHours %q must match HH:MM-HH:MM", window),
			)
		}
		cfg.Heartbeat.QuietHours = window
	}
	if hb.MaxPerDay != nil {
		if *hb.MaxPerDay < 1 || *hb.MaxPerDay > maxHeartbeatPerDay {
			return ProactiveConfig{}, invalidConfigError(
				path,
				"proactive.heartbeat.maxPerDay",
				"out_of_range",
				0,
				fmt.Errorf("maxPerDay must be between 1 and %d", maxHeartbeatPerDay),
			)
		}
		cfg.Heartbeat.MaxPerDay = *hb.MaxPerDay
	}
	return cfg, nil
}

func validQuietHours(window string) bool {
	start, end, ok := strings.Cut(window, "-")
	if !ok {
		return false
	}
	return validClockHM(strings.TrimSpace(start)) && validClockHM(strings.TrimSpace(end))
}

func validClockHM(value string) bool {
	if len(value) != 5 || value[2] != ':' {
		return false
	}
	h, err1 := strconv.Atoi(value[:2])
	m, err2 := strconv.Atoi(value[3:])
	return err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59
}

func parseProxy(path string, rawMode ProxyMode, rawURL string) (Proxy, error) {
	mode := rawMode
	if mode == "" {
		mode = ProxyModeEnvironment
	}
	switch mode {
	case ProxyModeEnvironment, ProxyModeDirect:
		if rawURL != "" {
			return Proxy{}, invalidConfigError(
				path,
				"proxyUrl",
				"invalid",
				0,
				fmt.Errorf("settings proxyUrl must be empty when proxyMode is %q", mode),
			)
		}
		return Proxy{Mode: mode}, nil
	case ProxyModeExplicit:
		if rawURL == "" {
			return Proxy{}, invalidConfigError(
				path,
				"proxyUrl",
				"required",
				0,
				errors.New("settings proxyUrl is required when proxyMode is explicit"),
			)
		}
		if !noSurroundingWhitespace(rawURL) {
			return Proxy{}, invalidConfigError(
				path,
				"proxyUrl",
				"invalid_url",
				0,
				errors.New("settings proxyUrl must not contain surrounding whitespace"),
			)
		}
		parsed, err := url.Parse(rawURL)
		if err != nil ||
			strings.ContainsAny(rawURL, "?#") ||
			parsed.Hostname() == "" ||
			parsed.Path != "" ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") {
			// proxyUrl 可能含代理鉴权凭据，错误根因严禁回显原始 URL。
			return Proxy{}, invalidConfigError(
				path,
				"proxyUrl",
				"invalid_url",
				0,
				errors.New("settings proxyUrl must be an absolute http/https URL without path, query, or fragment"),
			)
		}
		return Proxy{
			Mode: ProxyModeExplicit,
			URL:  parsed,
		}, nil
	default:
		return Proxy{}, invalidConfigError(
			path,
			"proxyMode",
			"invalid",
			0,
			fmt.Errorf("settings proxyMode %q must be environment, direct, or explicit", rawMode),
		)
	}
}
