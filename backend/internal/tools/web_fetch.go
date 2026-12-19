package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"praxis/core"
)

const (
	webFetchMaxBodyBytes = 2 << 20
	webFetchDefaultChars = 16000
	webFetchMaxChars     = 40000
	webFetchDefaultSec   = 20
	webFetchMaxSec       = 60
	webFetchUserAgent    = "Mozilla/5.0 (compatible; PraxisAssistant/1.0)"
)

type webFetchArgs struct {
	URL            string `json:"url"`
	MaxChars       *int   `json:"maxChars,omitempty"`
	TimeoutSeconds *int   `json:"timeoutSeconds,omitempty"`
}

var webFetchSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"url": {
			"type": "string",
			"description": "Absolute HTTP or HTTPS URL to fetch."
		},
		"maxChars": {
			"type": "integer",
			"minimum": 500,
			"maximum": 40000,
			"description": "Maximum characters of extracted text to return (default 16000)."
		},
		"timeoutSeconds": {
			"type": "integer",
			"minimum": 5,
			"maximum": 60,
			"description": "Request timeout in seconds (default 20)."
		}
	},
	"required": ["url"],
	"additionalProperties": false
}`)

var (
	reStripScript = regexp.MustCompile(`(?is)<(script|style|noscript|svg|iframe)[^>]*>.*?</(script|style|noscript|svg|iframe)>`)
	reHTMLTitle   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reBlockTag    = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|header|footer|blockquote|pre|hr)[^>]*>`)
	reAnyTag      = regexp.MustCompile(`(?s)<[^>]*>`)
	reMultiSpace  = regexp.MustCompile(`[ \t\f\r]+`)
	reMultiLine   = regexp.MustCompile(`\n{3,}`)
)

// NewWebFetch 构造只读联网网页抓取工具，复用到期与代理策略一致的 *http.Client。
func NewWebFetch(client *http.Client) Tool {
	return Function[webFetchArgs]{
		Name:              ToolNameWebFetch,
		Description:       "Fetch a public HTTP/HTTPS web page or text/JSON resource and return clean readable text.",
		InputSchema:       webFetchSchema,
		InputSchemaObject: decodeStaticSchemaObject(webFetchSchema),
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   true,
		PrepareArguments: func(args webFetchArgs, _ Environment) (webFetchArgs, *CallError) {
			rawURL := strings.TrimSpace(args.URL)
			parsed, err := url.Parse(rawURL)
			if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
				return args, invalidToolCallError("url", "invalid", "URL must be a valid http or https address.", err)
			}
			args.URL = parsed.String()
			if args.MaxChars != nil && (*args.MaxChars < 500 || *args.MaxChars > webFetchMaxChars) {
				return args, invalidToolCallError("maxChars", "out_of_range", "maxChars must be between 500 and 40000.", nil)
			}
			if args.TimeoutSeconds != nil && (*args.TimeoutSeconds < 5 || *args.TimeoutSeconds > webFetchMaxSec) {
				return args, invalidToolCallError("timeoutSeconds", "out_of_range", "timeoutSeconds must be between 5 and 60.", nil)
			}
			return args, nil
		},
		Execute: func(ctx context.Context, args webFetchArgs, _ Environment) ToolResult {
			return executeWebFetch(ctx, client, args)
		},
	}
}

func executeWebFetch(ctx context.Context, client *http.Client, args webFetchArgs) ToolResult {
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

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, args.URL, nil)
	if err != nil {
		return toolExecutionFailedResult("Failed to construct HTTP request.", err)
	}
	req.Header.Set("User-Agent", webFetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain;q=0.9,*/*;q=0.5")

	httpClient := client
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctx.Err())
		}
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return toolTimeoutResult("Fetching the URL timed out.", err)
		}
		return toolExecutionFailedResult("Failed to fetch the URL.", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBodyBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctx.Err())
		}
		return toolExecutionFailedResult("Failed to read response body.", err)
	}
	bodyTruncated := len(bodyBytes) > webFetchMaxBodyBytes
	if bodyTruncated {
		bodyBytes = bodyBytes[:webFetchMaxBodyBytes]
	}

	contentType := resp.Header.Get("Content-Type")
	text := string(bodyBytes)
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

	finalURL := args.URL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode >= 400 {
		return toolExecutionFailedResult(
			fmt.Sprintf("HTTP request returned status %d.", resp.StatusCode),
			fmt.Errorf("http status %d for %s", resp.StatusCode, finalURL),
		)
	}
	return jsonResult(struct {
		URL         string `json:"url"`
		FinalURL    string `json:"finalUrl"`
		StatusCode  int    `json:"statusCode"`
		ContentType string `json:"contentType"`
		Title       string `json:"title,omitempty"`
		Content     string `json:"content"`
		Truncated   bool   `json:"truncated"`
	}{
		URL:         args.URL,
		FinalURL:    finalURL,
		StatusCode:  resp.StatusCode,
		ContentType: contentType,
		Title:       title,
		Content:     text,
		Truncated:   truncated,
	})
}

func looksLikeHTML(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") {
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
	cleaned := reStripScript.ReplaceAllString(raw, "\n")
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
