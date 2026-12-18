// Package channel 定义与聊天平台无关的统一消息通道抽象、长文本分段原语与通用流式节流降级器。
package channel

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultThrottleInterval = 400 * time.Millisecond
	streamUpdateTimeout     = 15 * time.Second
)

// InboundMessage 表示任意聊天渠道收到的标准化入站消息。
type InboundMessage struct {
	Channel     string
	MessageID   string
	SenderID    string
	ReplyTarget string
	GroupID     string
	Text        string
	ReceivedAt  time.Time
	ReplyAnchor string
	Interactive bool
}

// StreamWriter 封装单次流式回复句柄；每次调用均传入截至当前的全量展示文本。
type StreamWriter interface {
	Update(ctx context.Context, fullText string) error
	Finish(ctx context.Context, finalText string) error
}

// Channel 是所有消息平台适配器必须实现的最小接口。
type Channel interface {
	Name() string
	Run(ctx context.Context, onMessage func(InboundMessage)) error
	Send(ctx context.Context, targetID, text, replyAnchor string) error
	BeginStream(ctx context.Context, targetID, replyAnchor string) (StreamWriter, error)
}

// ThrottledStream 对单轮回复执行节流合并刷出，并在流式通道异常或不支持时自动平滑降级为 Channel.Send。
type ThrottledStream struct {
	ch          Channel
	targetID    string
	replyAnchor string
	interval    time.Duration
	parentCtx   context.Context

	mu       sync.Mutex
	latest   string
	flushed  string
	dirty    bool
	closed   bool
	degraded bool
	writer   StreamWriter

	notify chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

// NewThrottledStream 构造绑定单次回复目标的节流流式输出器。
func NewThrottledStream(
	ctx context.Context,
	ch Channel,
	targetID string,
	replyAnchor string,
	interval time.Duration,
) *ThrottledStream {
	if interval <= 0 {
		interval = defaultThrottleInterval
	}
	s := &ThrottledStream{
		ch:          ch,
		targetID:    targetID,
		replyAnchor: replyAnchor,
		interval:    interval,
		parentCtx:   ctx,
		notify:      make(chan struct{}, 1),
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}
	go s.loop()
	return s
}

// Push 更新截至当前的完整展示文本并异步唤醒节流刷出，不阻塞上游事件回调。
func (s *ThrottledStream) Push(fullText string) {
	s.mu.Lock()
	if s.closed || s.degraded || fullText == s.latest {
		s.mu.Unlock()
		return
	}
	s.latest = fullText
	s.dirty = true
	s.mu.Unlock()

	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Finish 停止后台刷写协程并送达最终文本；若流式写入未启动或曾降级则通过 Channel.Send 兜底送达。
func (s *ThrottledStream) Finish(ctx context.Context, finalText string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	close(s.stop)
	<-s.done

	finalText = strings.TrimSpace(finalText)
	if finalText == "" {
		return nil
	}

	s.mu.Lock()
	writer := s.writer
	degraded := s.degraded
	s.mu.Unlock()

	if writer != nil && !degraded {
		if err := writer.Finish(ctx, finalText); err == nil {
			return nil
		} else {
			slog.Warn("stream finish failed; falling back to standard send", "channel", s.ch.Name(), "error", err)
		}
	}
	return s.ch.Send(ctx, s.targetID, finalText, s.replyAnchor)
}

func (s *ThrottledStream) loop() {
	defer close(s.done)

	var lastFlush time.Time
	for {
		select {
		case <-s.stop:
			return
		case <-s.parentCtx.Done():
			return
		case <-s.notify:
		}

		if wait := s.interval - time.Since(lastFlush); wait > 0 && !lastFlush.IsZero() {
			timer := time.NewTimer(wait)
			select {
			case <-s.stop:
				timer.Stop()
				return
			case <-s.parentCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		s.flushOnce()
		lastFlush = time.Now()
	}
}

func (s *ThrottledStream) flushOnce() {
	s.mu.Lock()
	if s.closed || s.degraded || !s.dirty {
		s.mu.Unlock()
		return
	}
	text := s.latest
	if text == "" || text == s.flushed {
		s.dirty = false
		s.mu.Unlock()
		return
	}
	writer := s.writer
	s.dirty = false
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(s.parentCtx, streamUpdateTimeout)
	defer cancel()

	if writer == nil {
		w, err := s.ch.BeginStream(ctx, s.targetID, s.replyAnchor)
		if err != nil {
			slog.Warn("begin stream failed; degrading to final send", "channel", s.ch.Name(), "error", err)
			s.markDegraded()
			return
		}
		if w == nil {
			s.markDegraded()
			return
		}
		s.mu.Lock()
		s.writer = w
		s.mu.Unlock()
		writer = w
	}

	if err := writer.Update(ctx, text); err != nil {
		slog.Warn("stream update failed; degrading to final send", "channel", s.ch.Name(), "error", err)
		s.markDegraded()
		return
	}
	s.mu.Lock()
	s.flushed = text
	s.mu.Unlock()
}

func (s *ThrottledStream) markDegraded() {
	s.mu.Lock()
	s.degraded = true
	s.mu.Unlock()
}

// SplitChunks 按平台单条消息字符上限优先沿段落与换行边界切分长文本。
func SplitChunks(text string, maxRunes int) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if maxRunes <= 0 || utf8.RuneCountInString(trimmed) <= maxRunes {
		return []string{trimmed}
	}
	var chunks []string
	rest := trimmed
	for utf8.RuneCountInString(rest) > maxRunes {
		runes := []rune(rest)
		cut := maxRunes
		window := string(runes[:cut])
		if idx := strings.LastIndex(window, "\n\n"); idx > len(window)/3 {
			cut = utf8.RuneCountInString(window[:idx])
		} else if idx := strings.LastIndex(window, "\n"); idx > len(window)/3 {
			cut = utf8.RuneCountInString(window[:idx])
		}
		chunk := strings.TrimSpace(string(runes[:cut]))
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		rest = strings.TrimSpace(string(runes[cut:]))
	}
	if rest != "" {
		chunks = append(chunks, rest)
	}
	return chunks
}
