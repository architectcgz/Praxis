package streaming

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
)

// EmitFunc 向有界事件通道投递单条协议中立流事件。
type EmitFunc func(provider.StreamEvent) error

// Limits 约束单条模型流使用的单帧上限、通道缓冲与错误响应正文读取上限。
type Limits struct {
	MaxFrameBytes       int
	EventBufferCapacity int
	MaxErrorBodyBytes   int
}

// Decoder 将协议原始 SSE 流解码为统一 StreamEvent 并返回结束原因。
type Decoder interface {
	Decode(context.Context, *SSEReader, EmitFunc) (provider.StopReason, error)
}

// Open 使用流式客户端发起请求并校验 2xx 与 text/event-stream 内容类型。
func (l Limits) Open(client *httpclient.Client, request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	response, err := client.DoStream(request)
	if err != nil {
		return nil, httpclient.ClassifyTransportError(ctx, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, httpclient.DecodeErrorResponse(response, l.MaxErrorBodyBytes)
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		_ = response.Body.Close()
		return nil, httpclient.ContractError(
			fmt.Errorf("provider did not return text/event-stream (got %q)", response.Header.Get("Content-Type")),
		)
	}
	return response, nil
}

// Start 启单协程将 SSE 响应解码为统一流事件；结束或取消时立即回收响应体并关闭通道。
func (l Limits) Start(
	ctx context.Context,
	response *http.Response,
	decoder Decoder,
	sensitiveValues ...string,
) <-chan provider.StreamEvent {
	events := make(chan provider.StreamEvent, l.EventBufferCapacity)
	go func() {
		defer close(events)
		defer response.Body.Close()
		stopClose := context.AfterFunc(ctx, func() { _ = response.Body.Close() })
		defer stopClose()

		emit := func(event provider.StreamEvent) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case events <- event:
				return nil
			}
		}
		stopReason, err := decoder.Decode(ctx, newSSEReader(response.Body, l.MaxFrameBytes), emit)
		_ = response.Body.Close()
		if err != nil {
			classified := classifyStreamError(ctx, err)
			events <- provider.StreamEvent{
				Kind: provider.StreamError,
				Err:  RedactError(classified, sensitiveValues),
			}
			return
		}
		events <- provider.StreamEvent{
			Kind:       provider.StreamComplete,
			StopReason: stopReason,
		}
	}()
	return events
}

// classifyStreamError 将流解码期间的异常按来源归类为外层取消、可重试网络/断流错或不可重试契约错。
func classifyStreamError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if _, already := errors.AsType[*core.Error](err); already {
		return err
	}
	if errors.Is(err, ErrUnexpectedEOF) ||
		errors.Is(err, ErrStreamRead) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, httpclient.ErrStreamIdleTimeout) {
		return httpclient.ClassifyTransportError(ctx, err)
	}
	if _, isNetErr := errors.AsType[net.Error](err); isNetErr {
		return httpclient.ClassifyTransportError(ctx, err)
	}
	return httpclient.ContractError(err)
}

// RedactError 擦除错误日志链中可能回显的协议签名或推理密文，同时完整保留核心错误码与可重试标注。
// 当错误链包含 *core.Error 时同步脱敏内部 Cause，防止解包 Cause 写日志时仍泄漏原始密文。
func RedactError(err error, sensitiveValues []string) error {
	if err == nil || len(sensitiveValues) == 0 {
		return err
	}
	original := err.Error()
	message := redactString(original, sensitiveValues)
	if message == original {
		return err
	}
	if coreErr, ok := errors.AsType[*core.Error](err); ok && coreErr != nil {
		var cause error
		if coreErr.Cause != nil {
			cause = errors.New(redactString(coreErr.Cause.Error(), sensitiveValues))
			if httpclient.IsRetryable(coreErr) {
				cause = httpclient.MarkRetryable(cause)
			}
		}
		return core.NewError(coreErr.Code, coreErr.Params, cause)
	}
	return redactedError{cause: err, message: message}
}

func redactString(text string, sensitiveValues []string) string {
	result := text
	for _, value := range sensitiveValues {
		if value != "" {
			result = strings.ReplaceAll(result, value, "[protocol state redacted]")
		}
	}
	return result
}

type redactedError struct {
	cause   error
	message string
}

// Error 返回已擦除敏感密文的安全诊断字符串。
func (e redactedError) Error() string { return e.message }

// Unwrap 保留原始错误链以供核心错误码匹配、取消检测与可重试性判断。
func (e redactedError) Unwrap() error { return e.cause }
