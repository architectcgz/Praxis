package config

import (
	"errors"
	"fmt"
	"net/url"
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
	Enabled         *bool   `json:"enabled,omitempty"`
	IntervalMinutes *int    `json:"intervalMinutes,omitempty"`
	MinIdleMinutes  *int    `json:"minIdleMinutes,omitempty"`
	QuietHours      *string `json:"quietHours,omitempty"`
	MaxPerDay       *int    `json:"maxPerDay,omitempty"`
}

func parseSettings(raw settingsFile, homeDir string) (Settings, *configFieldError) {
	approvalMode := core.ApprovalMode(strings.TrimSpace(string(raw.ApprovalMode)))
	if approvalMode == "" {
		approvalMode = core.ApprovalAsk
	} else if !approvalMode.Valid() {
		return Settings{}, invalidField(
			"approvalMode",
			"invalid",
			fmt.Errorf("settings approvalMode %q must be ask, auto, or bypass", approvalMode),
		)
	}

	workDir, fieldErr := parseWorkDir(homeDir, raw.WorkDir)
	if fieldErr != nil {
		return Settings{}, fieldErr
	}

	proxy, fieldErr := parseProxy(raw.ProxyMode, raw.ProxyURL)
	if fieldErr != nil {
		return Settings{}, fieldErr
	}

	proactive, fieldErr := parseProactive(raw.Proactive)
	if fieldErr != nil {
		return Settings{}, fieldErr
	}

	return Settings{
		ApprovalMode: approvalMode,
		WorkDir:      workDir,
		Proxy:        proxy,
		Proactive:    proactive,
	}, nil
}

func parseWorkDir(homeDir, raw string) (string, *configFieldError) {
	if strings.TrimSpace(raw) == "" {
		return homeDir, nil
	}
	normalized, err := platform.NormalizePath(homeDir, raw)
	if err != nil {
		return "", invalidField(
			"workDir",
			"invalid",
			fmt.Errorf("settings workDir is invalid: %w", err),
		)
	}
	return normalized, nil
}

func parseProactive(raw *proactiveConfigFile) (ProactiveConfig, *configFieldError) {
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
			return ProactiveConfig{}, invalidField(
				"proactive.timezone",
				"invalid",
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
			return ProactiveConfig{}, invalidField(
				"proactive.heartbeat.intervalMinutes",
				"out_of_range",
				fmt.Errorf("intervalMinutes must be between %d and %d", minHeartbeatIntervalMinutes, maxHeartbeatIntervalMinutes),
			)
		}
		cfg.Heartbeat.IntervalMinutes = *hb.IntervalMinutes
	}
	if hb.MinIdleMinutes != nil {
		if *hb.MinIdleMinutes < minHeartbeatMinIdleMinutes || *hb.MinIdleMinutes > maxHeartbeatMinIdleMinutes {
			return ProactiveConfig{}, invalidField(
				"proactive.heartbeat.minIdleMinutes",
				"out_of_range",
				fmt.Errorf("minIdleMinutes must be between %d and %d", minHeartbeatMinIdleMinutes, maxHeartbeatMinIdleMinutes),
			)
		}
		cfg.Heartbeat.MinIdleMinutes = *hb.MinIdleMinutes
	}
	if hb.QuietHours != nil {
		window := strings.TrimSpace(*hb.QuietHours)
		if window != "" && !validQuietHours(window) {
			return ProactiveConfig{}, invalidField(
				"proactive.heartbeat.quietHours",
				"invalid",
				fmt.Errorf("quietHours %q must match HH:MM-HH:MM", window),
			)
		}
		cfg.Heartbeat.QuietHours = window
	}
	if hb.MaxPerDay != nil {
		if *hb.MaxPerDay < 1 || *hb.MaxPerDay > maxHeartbeatPerDay {
			return ProactiveConfig{}, invalidField(
				"proactive.heartbeat.maxPerDay",
				"out_of_range",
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

func parseProxy(rawMode ProxyMode, rawURL string) (Proxy, *configFieldError) {
	mode := ProxyMode(strings.TrimSpace(string(rawMode)))
	if mode == "" {
		mode = ProxyModeEnvironment
	}
	switch mode {
	case ProxyModeEnvironment, ProxyModeDirect:
		// 非 explicit 模式允许保留旧 proxyUrl，便于单改 proxyMode 快速切换代理策略。
		return Proxy{Mode: mode}, nil
	case ProxyModeExplicit:
		proxyURL := strings.TrimSpace(rawURL)
		if proxyURL == "" {
			return Proxy{}, invalidField(
				"proxyUrl",
				"required",
				errors.New("settings proxyUrl is required when proxyMode is explicit"),
			)
		}
		parsed, err := url.Parse(proxyURL)
		if err != nil ||
			strings.ContainsAny(proxyURL, "?#") ||
			parsed.Hostname() == "" ||
			parsed.Path != "" ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") {
			// proxyUrl 可能含代理鉴权凭据，错误根因严禁回显原始 URL。
			return Proxy{}, invalidField(
				"proxyUrl",
				"invalid_url",
				errors.New("settings proxyUrl must be an absolute http/https URL without path, query, or fragment"),
			)
		}
		return Proxy{
			Mode: ProxyModeExplicit,
			URL:  parsed,
		}, nil
	default:
		return Proxy{}, invalidField(
			"proxyMode",
			"invalid",
			fmt.Errorf("settings proxyMode %q must be environment, direct, or explicit", mode),
		)
	}
}
