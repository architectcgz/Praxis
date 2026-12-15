package streaming

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"

	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
)

const (
	maxFrameBytes       = 2 << 20
	eventBufferCapacity = 16
)

// EmitFunc 向有界事件通道投递单条协议中立流事件。
type EmitFunc func(provider.StreamEvent) error

// Decoder 将协议原始 SSE 流解码为统一 StreamEvent 并返回结束原因。
type Decoder interface {
	Decode(context.Context, *SSEReader, EmitFunc) (provider.StopReason, error)
}

// Open 使用流式客户端发起请求并校验 2xx 与 text/event-stream 内容类型。
func Open(client *httpclient.Client, request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	response, err := client.DoStream(request)
	if err != nil {
		return nil, httpclient.ClassifyTransportError(ctx, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, httpclient.DecodeErrorResponse(response)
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
func Start(
	ctx context.Context,
	response *http.Response,
	decoder Decoder,
) <-chan provider.StreamEvent {
	events := make(chan provider.StreamEvent, eventBufferCapacity)
	go func() {
		defer close(events)
		defer response.Body.Close()
		stopClose := context.AfterFunc(ctx, func() { _ = response.Body.Close() })
		defer stopClose()

		// 只有用量或结束标记的流不能构成合法的 assistant 历史行。
		hasContent := false
		emit := func(event provider.StreamEvent) error {
			switch event.Kind {
			case provider.StreamToolCall, provider.StreamReasoningState:
				hasContent = true
			case provider.StreamTextDelta, provider.StreamThinkingDelta:
				hasContent = hasContent || event.Text != ""
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case events <- event:
				return nil
			}
		}
		stopReason, err := decoder.Decode(ctx, newSSEReader(ctx, response.Body, maxFrameBytes), emit)
		_ = response.Body.Close()
		if err == nil && !hasContent {
			err = httpclient.ContractError(errors.New("provider stream completed without content"))
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				err = ctxErr
			}
			events <- provider.StreamEvent{
				Kind: provider.StreamError,
				Err:  err,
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
