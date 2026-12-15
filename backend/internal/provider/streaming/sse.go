// Package streaming 提供 SSE 事件流限长解析、有界流式分发与取消回收。
package streaming

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"praxis/internal/provider/httpclient"
)

// errUnexpectedEOF 表示远程 SSE 流在协议终态事件到达前意外结束。
var errUnexpectedEOF = errors.New("provider stream ended before a terminal event")

// errFrameTooLarge 表示单条 SSE 帧字节数超过配置上限。
var errFrameTooLarge = errors.New("SSE frame exceeds size limit")

const initialScanBufferBytes = 1 << 10

// SSEEvent 是单条已完成空行闭合的 SSE 事件帧。
type SSEEvent struct {
	Type string
	Data string
}

// SSEReader 逐帧解析 text/event-stream 并严格执行单帧字节上限，在流读取边界直接归类取消、传输与超限错。
type SSEReader struct {
	ctx           context.Context
	scanner       *bufio.Scanner
	maxFrameBytes int
	firstLine     bool
}

// newSSEReader 按上限构造 SSE 帧解析器，同时约束单行长度与整帧累计字节数。
func newSSEReader(ctx context.Context, reader io.Reader, maxFrameBytes int) *SSEReader {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, min(initialScanBufferBytes, maxFrameBytes)), maxFrameBytes+2)
	scanner.Split(splitSSELine)
	return &SSEReader{
		ctx:           ctx,
		scanner:       scanner,
		maxFrameBytes: maxFrameBytes,
		firstLine:     true,
	}
}

// Next 按 SSE 规范拼接 data；仅遇到空行才提交事件，EOF、传输读取异常与超限帧直接返回外层 ctx.Err() 或结构化错误。
func (r *SSEReader) Next() (SSEEvent, error) {
	if err := r.ctx.Err(); err != nil {
		return SSEEvent{}, err
	}
	var event SSEEvent
	var data strings.Builder
	hasData, frameBytes := false, 0
	for r.scanner.Scan() {
		line := r.scanner.Text()
		if r.firstLine {
			line = strings.TrimPrefix(line, "\uFEFF")
			r.firstLine = false
		}
		frameBytes += len(line) + 1
		if frameBytes > r.maxFrameBytes {
			return SSEEvent{}, httpclient.ContractError(errFrameTooLarge)
		}
		if line == "" {
			if hasData && data.Len() > 0 {
				event.Data = data.String()
				return event, nil
			}
			event = SSEEvent{}
			data.Reset()
			hasData, frameBytes = false, 0
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event.Type = value
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(value)
			hasData = true
		}
	}
	if err := r.scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			if ctxErr := r.ctx.Err(); ctxErr != nil {
				return SSEEvent{}, ctxErr
			}
			return SSEEvent{}, httpclient.ContractError(errFrameTooLarge)
		}
		return SSEEvent{}, httpclient.ClassifyTransportError(
			r.ctx,
			fmt.Errorf("provider stream read failed: %w", err),
		)
	}
	return SSEEvent{}, httpclient.ClassifyTransportError(r.ctx, errUnexpectedEOF)
}

func splitSSELine(data []byte, atEOF bool) (int, []byte, error) {
	if index := bytes.IndexAny(data, "\r\n"); index >= 0 {
		if data[index] == '\r' && index+1 == len(data) && !atEOF {
			return 0, nil, nil
		}
		advance := index + 1
		if data[index] == '\r' && advance < len(data) && data[advance] == '\n' {
			advance++
		}
		return advance, data[:index], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
