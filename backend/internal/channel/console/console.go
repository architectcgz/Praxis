// Package console 提供零外部依赖的本地终端交互通道，便于无外部渠道时调试对话、记忆、工具与主动推送。
package console

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"praxis/internal/channel"
	"praxis/internal/platform"
)

const OwnerID = "local-owner"

// Channel 通过标准输入输出实现 channel.Channel 接口。
type Channel struct {
	in  io.Reader
	out io.Writer
	mu  sync.Mutex
}

// New 构造本地终端交互通道。
func New(in io.Reader, out io.Writer) *Channel {
	return &Channel{
		in:  in,
		out: out,
	}
}

func (c *Channel) Name() string { return "console" }

// Run 逐行读取用户输入并投递给上层路由，直至 EOF 或 ctx 取消。
func (c *Channel) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
	lines := make(chan string)
	readErr := make(chan error, 1)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(c.in)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		readErr <- scanner.Err()
	}()

	c.printPrompt()
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				if err := <-readErr; err != nil {
					return err
				}
				return nil
			}
			text := strings.TrimSpace(line)
			if text == "" {
				c.printPrompt()
				continue
			}
			onMessage(channel.InboundMessage{
				Channel:     c.Name(),
				MessageID:   platform.NewRequestID(),
				SenderID:    OwnerID,
				Text:        text,
				ReceivedAt:  time.Now().UTC(),
				ReplyAnchor: "console",
				Interactive: true,
			})
		}
	}
}

// Send 向终端输出完整消息（含主动推送、系统提示与审批请求）。
func (c *Channel) Send(_ context.Context, _, text, replyAnchor string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if replyAnchor == "" {
		_, err := fmt.Fprintf(c.out, "\n[Praxis 主动消息]\n%s\n\n> ", text)
		return err
	}
	_, err := fmt.Fprintf(c.out, "\n%s\n\n> ", text)
	return err
}

// BeginStream 开启终端实时增量流式打印句柄。
func (c *Channel) BeginStream(_ context.Context, _, _ string) (channel.StreamWriter, error) {
	return &consoleStream{ch: c}, nil
}

func (c *Channel) printPrompt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = fmt.Fprint(c.out, "> ")
}

type consoleStream struct {
	ch      *Channel
	printed string
	started bool
}

func (s *consoleStream) Update(_ context.Context, fullText string) error {
	s.ch.mu.Lock()
	defer s.ch.mu.Unlock()
	if !s.started {
		s.started = true
		_, _ = fmt.Fprint(s.ch.out, "\n")
	}
	if strings.HasPrefix(fullText, s.printed) {
		delta := fullText[len(s.printed):]
		s.printed = fullText
		if delta != "" {
			_, err := fmt.Fprint(s.ch.out, delta)
			return err
		}
		return nil
	}
	s.printed = fullText
	_, err := fmt.Fprintf(s.ch.out, "\n%s", fullText)
	return err
}

func (s *consoleStream) Finish(_ context.Context, finalText string) error {
	s.ch.mu.Lock()
	defer s.ch.mu.Unlock()
	if !s.started {
		_, err := fmt.Fprintf(s.ch.out, "\n%s\n\n> ", finalText)
		return err
	}
	if strings.HasPrefix(finalText, s.printed) {
		tail := finalText[len(s.printed):]
		_, err := fmt.Fprintf(s.ch.out, "%s\n\n> ", tail)
		return err
	}
	_, err := fmt.Fprintf(s.ch.out, "\n%s\n\n> ", finalText)
	return err
}
