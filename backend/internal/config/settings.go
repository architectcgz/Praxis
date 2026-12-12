package config

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"praxis/core"
)

// ProxyMode 表示上游模型请求的网络代理策略。
type ProxyMode string

const (
	ProxyModeEnvironment ProxyMode = "environment"
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeExplicit    ProxyMode = "explicit"
)

// Proxy 保存加载期已校验解析的网络代理策略；仅当 Mode 为 explicit 时 URL 非 nil。
type Proxy struct {
	Mode ProxyMode
	URL  *url.URL
}

// Settings 保存进程级全局审批默认模式与网络代理策略。
type Settings struct {
	TitleModel   *core.ModelChoice
	ApprovalMode core.ApprovalMode
	Proxy        Proxy
}

type settingsFile struct {
	TitleModel   *core.ModelChoice `json:"titleModel,omitempty"`
	ApprovalMode core.ApprovalMode `json:"approvalMode,omitempty"`
	ProxyMode    ProxyMode         `json:"proxyMode,omitempty"`
	ProxyURL     string            `json:"proxyUrl,omitempty"`
}

// LoadSettings 只读加载 settings.json，解析全局默认审批模式（缺省 ask）与网络代理策略（缺省 environment）。
func LoadSettings(ctx context.Context, root DataRoot) (Settings, error) {
	if err := contextError(ctx); err != nil {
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

	proxy, err := parseProxy(root.SettingsFile, raw.ProxyMode, raw.ProxyURL)
	if err != nil {
		return Settings{}, err
	}
	return Settings{
		TitleModel:   raw.TitleModel,
		ApprovalMode: approvalMode,
		Proxy:        proxy,
	}, nil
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
			parsed.ForceQuery ||
			parsed.RawQuery != "" ||
			parsed.Fragment != "" ||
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
