// Package openaisdk 封装 OpenAI 官方 Go SDK 家族共享的请求选项与阶段化错误转换。
package openaisdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/ssestream"

	"praxis/core"
	"praxis/internal/provider/httpclient"
)

// NormalizeBaseURL 补齐 OpenAI SDK 要求的 /v1/ 基址后缀，保证原有根地址配置零破坏。
func NormalizeBaseURL(raw string) string {
	trimmed := strings.TrimRight(raw, "/")
	if !strings.HasSuffix(trimmed, "/v1") {
		trimmed += "/v1"
	}
	return trimmed + "/"
}

// RequestOptions 构造 OpenAI 官方 SDK 单次请求的共享选项（含禁用 SDK 内置重试与本机 HTTP 放行）。
func RequestOptions(baseURL, apiKey string, httpClient *http.Client) []option.RequestOption {
	opts := []option.RequestOption{
		option.WithBaseURL(baseURL),
		option.WithAPIKey(apiKey),
		option.WithHTTPClient(httpClient),
		option.WithMaxRetries(0),
	}
	if strings.HasPrefix(baseURL, "http://") {
		opts = append(opts, option.WithUnsafeAllowHTTP())
	}
	return opts
}

// RequestError 处理 HTTP 请求与建流阶段的错误：依次处理外层取消、HTTP 非 2xx API 错误与传输/解码错误。
func RequestError(ctx context.Context, protocol string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if apiErr, ok := errors.AsType[*openai.Error](err); ok {
		return httpError(protocol, apiErr)
	}
	return httpclient.NonAPIError(ctx, err)
}

// StreamReadError 处理 SSE 读流阶段错误：优先透传外层取消，其次解析流内嵌错误帧，其余按断流超时或坏帧归类。
func StreamReadError(ctx context.Context, protocol string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if streamErr, ok := errors.AsType[*ssestream.StreamError](err); ok {
		return sseErrorFrame(protocol, streamErr)
	}
	return httpclient.NonAPIError(ctx, err)
}

func httpError(protocol string, apiErr *openai.Error) error {
	var params map[string]any
	if apiErr.StatusCode >= http.StatusBadRequest {
		params = map[string]any{core.ErrParamHTTPStatus: apiErr.StatusCode}
	}
	retryable := httpclient.IsRetryableHTTPStatus(apiErr.StatusCode) ||
		httpclient.IsRetryableErrorCode(apiErr.Type) ||
		httpclient.IsRetryableErrorCode(apiErr.Code)

	detail := httpclient.SanitizeErrorText(apiErr.Message)
	if detail == "" {
		detail = httpclient.SanitizeErrorText(apiErr.RawJSON())
	}
	tag := apiErr.Code
	if tag == "" {
		tag = apiErr.Type
	}
	var cause error
	switch {
	case tag != "" && detail != "":
		cause = fmt.Errorf("%s request failed with HTTP %d (%s): %s", protocol, apiErr.StatusCode, tag, detail)
	case detail != "":
		cause = fmt.Errorf("%s request failed with HTTP %d: %s", protocol, apiErr.StatusCode, detail)
	default:
		cause = fmt.Errorf(
			"%s request failed with HTTP %d: %s",
			protocol,
			apiErr.StatusCode,
			http.StatusText(apiErr.StatusCode),
		)
	}
	return httpclient.ProviderError(params, retryable, cause)
}

func sseErrorFrame(protocol string, streamErr *ssestream.StreamError) error {
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(streamErr.Event.Data, &envelope) == nil &&
		(envelope.Error.Type != "" || envelope.Error.Code != "" || envelope.Error.Message != "") {
		retryable := httpclient.IsRetryableErrorCode(envelope.Error.Type) ||
			httpclient.IsRetryableErrorCode(envelope.Error.Code)
		tag := envelope.Error.Code
		if tag == "" {
			tag = envelope.Error.Type
		}
		detail := httpclient.SanitizeErrorText(envelope.Error.Message)
		switch {
		case tag != "" && detail != "":
			return httpclient.ProviderError(
				nil,
				retryable,
				fmt.Errorf("%s upstream error (%s): %s", protocol, tag, detail),
			)
		case tag != "":
			return httpclient.ProviderError(
				nil,
				retryable,
				fmt.Errorf("%s upstream error (%s)", protocol, tag),
			)
		default:
			return httpclient.ProviderError(
				nil,
				retryable,
				fmt.Errorf("%s upstream error: %s", protocol, detail),
			)
		}
	}
	return httpclient.ProviderError(
		nil,
		false,
		fmt.Errorf("%s stream error: %s", protocol, httpclient.SanitizeErrorText(streamErr.Message)),
	)
}
