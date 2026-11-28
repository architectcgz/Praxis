package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"praxis/internal/security"
)

// Settings 保存全局授权与代理配置，会话可以覆盖 ApprovalMode。
type Settings struct {
	ApprovalMode security.ApprovalMode `json:"approvalMode"`
	ProxyMode    string                `json:"proxyMode,omitempty"`
	ProxyURL     string                `json:"proxyUrl,omitempty"`
	Proxy        Proxy                 `json:"-"`
}

// Proxy 表示环境代理、显式地址或直连，地址在加载时已校验。
type Proxy struct {
	FromEnvironment bool
	URL             *url.URL
}

// LoadSettings 只读加载现有配置；缺失、非法字段和非 canonical 模式均返回错误，不创建或修改文件。
func LoadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, &ConfigurationError{Path: path, Err: fmt.Errorf("read settings: %w", err)}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var value Settings
	if err := decoder.Decode(&value); err != nil {
		return Settings{}, &ConfigurationError{
			Path:   path,
			Err:    fmt.Errorf("decode settings: %w", err),
			Detail: "Settings must be a JSON object containing approvalMode and optional proxyMode and proxyUrl fields only.",
		}
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("settings contain trailing JSON data")
		}
		return Settings{}, &ConfigurationError{
			Path:   path,
			Err:    fmt.Errorf("decode trailing settings: %w", err),
			Detail: "Settings must contain exactly one JSON object without trailing data.",
		}
	}
	if !value.ApprovalMode.Valid() {
		return Settings{}, &ConfigurationError{
			Path:   path,
			Err:    errors.New("settings approval mode is invalid"),
			Detail: "approvalMode must be ask, auto or yolo.",
		}
	}
	proxy, err := parseProxy(value.ProxyMode, value.ProxyURL)
	if err != nil {
		return Settings{}, &ConfigurationError{
			Path:   path,
			Err:    fmt.Errorf("settings proxy is invalid: %w", err),
			Detail: "proxyMode defaults to environment and must be environment, direct or explicit. environment and direct require an empty proxyUrl; explicit requires a normalized absolute HTTP or HTTPS proxyUrl without a path, query or fragment.",
		}
	}
	value.Proxy = proxy
	return value, nil
}

// parseProxy 省略模式时使用环境代理；仅 explicit 模式接受非空代理地址。
func parseProxy(mode, value string) (Proxy, error) {
	if (mode == "" || mode == "environment") && value == "" {
		return Proxy{FromEnvironment: true}, nil
	}
	if mode == "direct" && value == "" {
		return Proxy{}, nil
	}
	if mode != "explicit" || value == "" {
		return Proxy{}, errors.New("proxyMode must be environment or direct without proxyUrl, or explicit with proxyUrl")
	}
	if !canonicalString(value) {
		return Proxy{}, errors.New("proxy URL must be normalized")
	}
	parsed, err := url.Parse(value)
	if err != nil ||
		parsed == nil ||
		parsed.Host == "" ||
		parsed.Path != "" ||
		parsed.RawQuery != "" ||
		parsed.Fragment != "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return Proxy{}, errors.New(
			"proxy URL must be an absolute HTTP or HTTPS URL without a path, query, or fragment",
		)
	}
	return Proxy{URL: parsed}, nil
}
