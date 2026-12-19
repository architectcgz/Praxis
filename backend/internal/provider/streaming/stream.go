// Package streaming 提供有界模型流事件通道驱动与取消即时关闭保护。
package streaming

import (
	"context"
	"io"
	"sync"

	"praxis/internal/provider"
)

const eventBufferCapacity = 16

// EmitFunc 向有界事件通道投递单条协议中立流事件。
type EmitFunc func(provider.StreamEvent) error

// Start 启单协程驱动模型流读取并输出统一 StreamEvent；结束或取消时立即关闭底层流并关闭事件通道。
func Start(
	ctx context.Context,
	closer io.Closer,
	run func(EmitFunc) (provider.StopReason, error),
) <-chan provider.StreamEvent {
	events := make(chan provider.StreamEvent, eventBufferCapacity)
	closeStream := sync.OnceFunc(func() {
		_ = closer.Close()
	})
	go func() {
		defer close(events)
		defer closeStream()
		stopClose := context.AfterFunc(ctx, closeStream)
		defer stopClose()

		emit := func(event provider.StreamEvent) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case events <- event:
				return nil
			}
		}

		stopReason, err := run(emit)
		closeStream()
		if ctxErr := ctx.Err(); ctxErr != nil {
			select {
			case events <- provider.StreamEvent{
				Kind: provider.StreamError,
				Err:  ctxErr,
			}:
			default:
			}
			return
		}
		if err != nil {
			select {
			case <-ctx.Done():
			case events <- provider.StreamEvent{
				Kind: provider.StreamError,
				Err:  err,
			}:
			}
			return
		}
		select {
		case <-ctx.Done():
		case events <- provider.StreamEvent{
			Kind:       provider.StreamComplete,
			StopReason: stopReason,
		}:
		}
	}()
	return events
}
