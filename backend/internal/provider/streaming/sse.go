// Package streaming 提供 SSE 事件流限长解析、有界流式分发、取消回收与 Token 用量归并。
package streaming

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrUnexpectedEOF 表示远程 SSE 流在协议终态事件到达前意外结束。
var ErrUnexpectedEOF = errors.New("provider stream ended before a terminal event")

// ErrStreamRead 表示读取远程 SSE 响应体时发生底层网络或传输中断。
var ErrStreamRead = errors.New("provider stream read failed")

// ErrFrameTooLarge 表示单条 SSE 帧字节数超过配置上限。
var ErrFrameTooLarge = errors.New("SSE frame exceeds size limit")

const initialScanBufferBytes = 1 << 10

// SSEEvent 是单条已完成空行闭合的 SSE 事件帧。
type SSEEvent struct {
	Type string
	Data string
	ID   string
}

// SSEReader 逐帧解析 text/event-stream 并严格执行单帧字节上限。
type SSEReader struct {
	scanner       *bufio.Scanner
	maxFrameBytes int
	firstLine     bool
}

// newSSEReader 按上限构造 SSE 帧解析器，同时约束单行长度与整帧累计字节数。
func newSSEReader(reader io.Reader, maxFrameBytes int) *SSEReader {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, min(initialScanBufferBytes, maxFrameBytes)), maxFrameBytes+2)
	scanner.Split(splitSSELine)
	return &SSEReader{
		scanner:       scanner,
		maxFrameBytes: maxFrameBytes,
		firstLine:     true,
	}
}

// Next 按 SSE 规范拼接 data；仅遇到空行才提交事件，EOF 不提交未闭合帧。
func (r *SSEReader) Next() (SSEEvent, error) {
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
			return SSEEvent{}, ErrFrameTooLarge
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
		case "id":
			if !strings.ContainsRune(value, '\x00') {
				event.ID = value
			}
		}
	}
	if err := r.scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return SSEEvent{}, ErrFrameTooLarge
		}
		return SSEEvent{}, fmt.Errorf("%w: %w", ErrStreamRead, err)
	}
	return SSEEvent{}, io.EOF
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
