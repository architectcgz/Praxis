package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/toolcore"
)

const (
	webFetchMaxBodyBytes = 2 << 20
	webFetchDefaultChars = 16000
	webFetchMaxChars     = 40000
	webFetchDefaultSec   = 20
	webFetchMaxSec       = 60
	webFetchMaxRedirects = 5
	webFetchDNSTimeout   = 5 * time.Second
	webFetchUserAgent    = "Mozilla/5.0 (compatible; PraxisAssistant/2.0)"
)

var (
	prefixCGNAT      = netip.MustParsePrefix("100.64.0.0/10")
	prefixZeroNet    = netip.MustParsePrefix("0.0.0.0/8")
	prefixMetadataV6 = netip.MustParsePrefix("fd00:ec2::/32")

	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reStripNoise  = regexp.MustCompile(
		`(?is)<(script|style|noscript|svg|iframe|head)[^>]*>.*?</(script|style|noscript|svg|iframe|head)>`,
	)
	reHTMLTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reBlockTag  = regexp.MustCompile(
		`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|header|footer|blockquote|pre|hr)[^>]*>`,
	)
	reAnyTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	reMultiSpace = regexp.MustCompile(`[ \t\f\r]+`)
	reMultiLine  = regexp.MustCompile(`\n{3,}`)
)

var webFetchSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "url": {
      "type": "string",
      "description": "Public HTTP or HTTPS URL to fetch."
    },
    "maxChars": {
      "type": "integer",
      "minimum": 500,
      "maximum": 40000,
      "description": "Maximum extracted characters to return (default 16000, max 40000)."
    },
    "timeoutSeconds": {
      "type": "integer",
      "minimum": 5,
      "maximum": 60,
      "description": "Request timeout in seconds (default 20, max 60)."
    }
  },
  "required": ["url"],
  "additionalProperties": false
}`)

type webFetchArgs struct {
	URL            string `json:"url"`
	MaxChars       *int   `json:"maxChars,omitempty"`
	TimeoutSeconds *int   `json:"timeoutSeconds,omitempty"`
}

// NewWebFetch 构造代理安全的只读网页抓取工具：
// 请求前与每次重定向均校验目标主机及解析 IP 远离内网/回环/元数据网段；
// 直连模式启用 DialContext IP 固定防 DNS 重绑定，代理模式不破坏本地 127.0.0.1 代理。
func NewWebFetch(proxy provider.Proxy) toolcore.Tool {
	fetcher := newSafeWebFetcher(proxy)
	return toolcore.Function[webFetchArgs]{
		Name:         ToolNameWebFetch,
		Description:  "Fetch a public HTTP/HTTPS web page or text/JSON resource and return clean readable text.",
		InputSchema:  webFetchSchema,
		ReadOnly:     true,
		SkipApproval: true,
		ValidateArgs: func(ctx context.Context, _ toolcore.Environment, args webFetchArgs) (webFetchArgs, error) {
			parsed, err := validatePublicTargetURL(ctx, args.URL)
			if err != nil {
				return args, err
			}
			args.URL = parsed.String()
			if args.MaxChars != nil && (*args.MaxChars < 500 || *args.MaxChars > webFetchMaxChars) {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("maxChars 必须在 500 到 %d 之间。", webFetchMaxChars),
					errors.New("web_fetch maxChars out of range"),
				)
			}
			if args.TimeoutSeconds != nil && (*args.TimeoutSeconds < 5 || *args.TimeoutSeconds > webFetchMaxSec) {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("timeoutSeconds 必须在 5 到 %d 之间。", webFetchMaxSec),
					errors.New("web_fetch timeoutSeconds out of range"),
				)
			}
			return args, nil
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args webFetchArgs) (toolcore.ToolResult, error) {
			return fetcher.fetch(ctx, args)
		},
	}
}

type safeWebFetcher struct {
	proxied *http.Transport
	direct  *http.Transport
	client  *http.Client
}

func newSafeWebFetcher(proxy provider.Proxy) *safeWebFetcher {
	proxied := provider.NewHTTPTransport(proxy)
	direct := provider.NewHTTPTransport(provider.Proxy{Mode: provider.ProxyModeDirect})
	direct.DialContext = safeDirectDialContext

	f := &safeWebFetcher{
		proxied: proxied,
		direct:  direct,
	}
	f.client = &http.Client{
		Transport: proxyAwareSSRFTransport{
			proxied: proxied,
			direct:  direct,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webFetchMaxRedirects {
				return core.NewError(
					core.ErrInvalidInput,
					"网页重定向次数过多（超过 5 次）。",
					errors.New("too many redirects"),
				)
			}
			if _, err := validatePublicTargetURL(req.Context(), req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
	return f
}

type proxyAwareSSRFTransport struct {
	proxied *http.Transport
	direct  *http.Transport
}

func (t proxyAwareSSRFTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.proxied != nil && t.proxied.Proxy != nil {
		if proxyURL, err := t.proxied.Proxy(req); err == nil && proxyURL != nil {
			// 经由本地或远程代理发出请求时，跳过直连 DialContext IP 固定以免拦截 127.0.0.1 代理。
			return t.proxied.RoundTrip(req)
		}
	}
	return t.direct.RoundTrip(req)
}

func (f *safeWebFetcher) fetch(ctx context.Context, args webFetchArgs) (toolcore.ToolResult, error) {
	maxChars := webFetchDefaultChars
	if args.MaxChars != nil {
		maxChars = *args.MaxChars
	}
	timeoutSec := webFetchDefaultSec
	if args.TimeoutSeconds != nil {
		timeoutSec = *args.TimeoutSeconds
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	// 执行前再次校验目标 URL，防止准备与执行间隔期间的 DNS 变更。
	if _, err := validatePublicTargetURL(reqCtx, args.URL); err != nil {
		return toolcore.ToolResult{}, err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, args.URL, nil)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"构造 HTTP 请求失败。",
			fmt.Errorf("build web_fetch request: %w", err),
		)
	}
	req.Header.Set("User-Agent", webFetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain;q=0.9,*/*;q=0.5")

	resp, err := f.client.Do(req)
	if err != nil {
		if appErr, ok := errors.AsType[*core.AppError](err); ok {
			return toolcore.ToolResult{}, appErr
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
		}
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrTimeout,
				"抓取目标网页超时，请稍后重试。",
				fmt.Errorf("web_fetch timeout: %w", err),
			)
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrUpstream,
			"抓取目标网页失败，请检查网址是否可访问。",
			fmt.Errorf("web_fetch request failed: %w", err),
		)
	}
	defer func() { _ = resp.Body.Close() }()

	contentType := resp.Header.Get("Content-Type")
	if isBinaryMediaType(contentType) {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("目标资源为不支持的二进制媒体类型（%s）。", contentType),
			fmt.Errorf("unsupported binary content type %q", contentType),
		)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBodyBytes+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrUpstream,
			"读取网页响应正文失败。",
			fmt.Errorf("read web_fetch body: %w", err),
		)
	}
	bodyTruncated := len(bodyBytes) > webFetchMaxBodyBytes
	if bodyTruncated {
		bodyBytes = bodyBytes[:webFetchMaxBodyBytes]
	}

	probeLen := min(len(bodyBytes), 4096)
	if bytes.IndexByte(bodyBytes[:probeLen], 0) >= 0 {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"目标响应包含二进制数据，不支持作为网页文本读取。",
			errors.New("web_fetch response contains NUL bytes"),
		)
	}

	bodyBytes = bytes.TrimPrefix(bodyBytes, []byte{0xEF, 0xBB, 0xBF})
	text, charsetWarning := decodeFetchedText(bodyBytes, contentType)

	finalURL := args.URL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrUpstream,
			fmt.Sprintf("目标网站返回 HTTP %d 错误。", resp.StatusCode),
			fmt.Errorf("web_fetch HTTP %d for %s", resp.StatusCode, finalURL),
		)
	}

	title := ""
	if looksLikeHTML(contentType, text) {
		title, text = extractHTMLText(text)
	} else {
		text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	}

	truncated := bodyTruncated
	if utf8.RuneCountInString(text) > maxChars {
		runes := []rune(text)
		text = strings.TrimSpace(string(runes[:maxChars]))
		truncated = true
	}

	return jsonResult(struct {
		URL            string `json:"url"`
		FinalURL       string `json:"finalUrl"`
		StatusCode     int    `json:"statusCode"`
		ContentType    string `json:"contentType"`
		Title          string `json:"title,omitempty"`
		CharsetWarning string `json:"charsetWarning,omitempty"`
		Content        string `json:"content"`
		Truncated      bool   `json:"truncated,omitzero"`
	}{
		URL:            args.URL,
		FinalURL:       finalURL,
		StatusCode:     resp.StatusCode,
		ContentType:    contentType,
		Title:          title,
		CharsetWarning: charsetWarning,
		Content:        text,
		Truncated:      truncated,
	})
}

func validatePublicTargetURL(ctx context.Context, raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil ||
		parsed.Hostname() == "" ||
		parsed.User != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"URL 必须是合法的公开 http 或 https 地址。",
			fmt.Errorf("invalid fetch URL %q", raw),
		)
	}

	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if isBlockedHostName(host) {
		return nil, ssrfBlockedError(host, "blocked private or local hostname")
	}

	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if isBlockedIP(ip) {
			return nil, ssrfBlockedError(host, "blocked private or loopback IP")
		}
		return parsed, nil
	}

	dnsCtx, cancel := context.WithTimeout(ctx, webFetchDNSTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(dnsCtx, "ip", host)
	if err == nil {
		for _, ip := range addrs {
			if isBlockedIP(ip) {
				return nil, ssrfBlockedError(host, fmt.Sprintf("resolved to blocked IP %s", ip))
			}
		}
	}
	return parsed, nil
}

func safeDirectDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	cleanHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if isBlockedHostName(cleanHost) {
		return nil, ssrfBlockedError(cleanHost, "direct dial blocked private hostname")
	}

	var candidates []netip.Addr
	if ip, parseErr := netip.ParseAddr(cleanHost); parseErr == nil {
		if isBlockedIP(ip) {
			return nil, ssrfBlockedError(cleanHost, "direct dial blocked IP literal")
		}
		candidates = []netip.Addr{ip}
	} else {
		addrs, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", cleanHost)
		if lookupErr != nil {
			return nil, lookupErr
		}
		for _, ip := range addrs {
			if isBlockedIP(ip) {
				return nil, ssrfBlockedError(cleanHost, fmt.Sprintf("direct dial blocked resolved IP %s", ip))
			}
			candidates = append(candidates, ip)
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no routable public IP found for %q", host)
	}

	dialer := net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	var lastErr error
	for _, ip := range candidates {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func isBlockedHostName(host string) bool {
	if host == "" ||
		host == "localhost" ||
		host == "metadata" ||
		host == "metadata.google.internal" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return true
	}
	return false
}

func isBlockedIP(raw netip.Addr) bool {
	ip := raw.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	if prefixCGNAT.Contains(ip) || prefixZeroNet.Contains(ip) || prefixMetadataV6.Contains(ip) {
		return true
	}
	return false
}

func ssrfBlockedError(host, detail string) error {
	return core.NewError(
		core.ErrUnauthorized,
		"安全策略禁止抓取本机、内网或云元数据地址。",
		fmt.Errorf("ssrf guard rejected %q: %s", host, detail),
	)
}

func isBinaryMediaType(contentType string) bool {
	if strings.TrimSpace(contentType) == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	switch {
	case strings.HasPrefix(mediaType, "image/"),
		strings.HasPrefix(mediaType, "audio/"),
		strings.HasPrefix(mediaType, "video/"),
		strings.HasPrefix(mediaType, "font/"):
		return true
	case mediaType == "application/octet-stream",
		mediaType == "application/pdf",
		mediaType == "application/zip",
		mediaType == "application/gzip",
		mediaType == "application/x-tar",
		mediaType == "application/wasm":
		return true
	default:
		return false
	}
}

func decodeFetchedText(raw []byte, contentType string) (string, string) {
	warning := ""
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		if cs := strings.ToLower(strings.TrimSpace(params["charset"])); cs != "" &&
			cs != "utf-8" && cs != "utf8" && cs != "us-ascii" && cs != "ascii" {
			warning = fmt.Sprintf("response declared non-UTF-8 charset %q; invalid bytes replaced", cs)
		}
	}
	if utf8.Valid(raw) {
		return string(raw), warning
	}
	if warning == "" {
		warning = "response contained non-UTF-8 bytes replaced with U+FFFD"
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD"), warning
}

func looksLikeHTML(contentType, body string) bool {
	if strings.Contains(strings.ToLower(contentType), "html") {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(body))
	return strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html")
}

func extractHTMLText(raw string) (string, string) {
	var title string
	if m := reHTMLTitle.FindStringSubmatch(raw); len(m) == 2 {
		title = strings.TrimSpace(html.UnescapeString(reAnyTag.ReplaceAllString(m[1], "")))
	}
	cleaned := reHTMLComment.ReplaceAllString(raw, " ")
	cleaned = reStripNoise.ReplaceAllString(cleaned, "\n")
	cleaned = reBlockTag.ReplaceAllString(cleaned, "\n")
	cleaned = reAnyTag.ReplaceAllString(cleaned, " ")
	cleaned = html.UnescapeString(cleaned)
	cleaned = reMultiSpace.ReplaceAllString(cleaned, " ")

	lines := strings.Split(cleaned, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	text := reMultiLine.ReplaceAllString(strings.Join(out, "\n"), "\n\n")
	return title, strings.TrimSpace(text)
}
