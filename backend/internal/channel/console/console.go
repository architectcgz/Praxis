// Package console 提供零外部依赖的本地终端交互通道，支持私聊与群聊本地调试。
package console

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"praxis/internal/channel"
	"praxis/internal/platform"
)

const (
	// OwnerID 是本地终端交互模式下的固定主人发送者标识。
	OwnerID = "local-owner"

	consoleReplyAnchor = "console"
	scannerInitialBuf  = 64 * 1024
	scannerMaxBuf      = 1024 * 1024
)

var _ channel.Channel = (*Channel)(nil)

// Channel 通过标准输入输出实现 channel.Channel 接口。
type Channel struct {
	in      io.Reader
	out     io.Writer
	groupID string

	mu        sync.Mutex
	msgSeq    atomic.Uint64
	closeOnce sync.Once
	closed    chan struct{}
}

// New 构造本地单聊终端交互通道。
func New(in io.Reader, out io.Writer) *Channel {
	return &Channel{
		in:     in,
		out:    out,
		closed: make(chan struct{}),
	}
}

// NewGroup 构造模拟群聊房间的本地终端调试通道。
func NewGroup(in io.Reader, out io.Writer, groupID string) *Channel {
	return &Channel{
		in:      in,
		out:     out,
		groupID: strings.TrimSpace(groupID),
		closed:  make(chan struct{}),
	}
}

// Name 返回通道名称。
func (c *Channel) Name() string { return "console" }

// Close 发送非阻塞关闭信号以提前结束终端读取循环；可重复调用。
func (c *Channel) Close() {
	c.closeOnce.Do(func() {
		close(c.closed)
	})
}

// Run 逐行读取用户输入并投递给上层路由，直至 EOF、Close 或 ctx 取消。
func (c *Channel) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
	lines := make(chan string, 1)
	readErr := make(chan error, 1)
	stopReader := make(chan struct{})
	defer close(stopReader)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(c.in)
		scanner.Buffer(make([]byte, 0, scannerInitialBuf), scannerMaxBuf)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-stopReader:
				return
			case <-c.closed:
				return
			case <-ctx.Done():
				return
			}
		}
		select {
		case readErr <- scanner.Err():
		default:
		}
	}()

	c.printPrompt()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.closed:
			return nil
		case line, ok := <-lines:
			if !ok {
				select {
				case err := <-readErr:
					return err
				default:
					return nil
				}
			}
			text := strings.TrimSpace(line)
			if text == "" {
				c.printPrompt()
				continue
			}
			isGroup := c.groupID != ""
			replyTarget := OwnerID
			if isGroup {
				replyTarget = c.groupID
			}
			msgID := fmt.Sprintf("console_%d_%s", c.msgSeq.Add(1), platform.NewShortID())
			onMessage(channel.InboundMessage{
				Channel:       c.Name(),
				MessageID:     msgID,
				SenderID:      OwnerID,
				SenderName:    OwnerID,
				ReplyTarget:   replyTarget,
				GroupID:       c.groupID,
				Text:          text,
				ReceivedAt:    time.Now().UTC(),
				ReplyAnchor:   consoleReplyAnchor,
				IsGroup:       isGroup,
				AddressedToMe: true,
				Interactive:   true,
			})
		}
	}
}

// Send 向终端输出完整消息，按回复锚点区分被动回复与主动推送。
func (c *Channel) Send(_ context.Context, target channel.OutboundTarget, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if target.ReplyAnchor == "" {
		_, err := fmt.Fprintf(c.out, "\n[Praxis 主动消息]\n%s\n\n> ", text)
		return err
	}
	_, err := fmt.Fprintf(c.out, "\n%s\n\n> ", text)
	return err
}

// SendImage 在本地调试终端打印表情包出站占位回执。
func (c *Channel) SendImage(
	_ context.Context,
	target channel.OutboundTarget,
	fileName string,
	data []byte,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if target.ReplyAnchor == "" {
		_, err := fmt.Fprintf(c.out, "\n[Praxis 主动表情包: %s (%d bytes)]\n\n> ", fileName, len(data))
		return err
	}
	_, err := fmt.Fprintf(c.out, "\n[表情包: %s (%d bytes)]\n\n> ", fileName, len(data))
	return err
}

// BeginStream 开启终端实时增量流式打印句柄。
func (c *Channel) BeginStream(_ context.Context, _ channel.OutboundTarget) (channel.StreamWriter, error) {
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
