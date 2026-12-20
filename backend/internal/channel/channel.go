// Package channel 定义与聊天平台无关的统一消息通道抽象、长文本分段原语与防重复气泡的流式节流输出器。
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

// Attachment 描述入站消息携带的附件元数据。
type Attachment struct {
	Kind     string
	URL      string
	FileName string
}

// InboundMessage 表示任意聊天渠道收到的标准化入站消息。
type InboundMessage struct {
	Channel       string
	MessageID     string
	SenderID      string
	SenderName    string
	SenderIsBot   bool
	ReplyTarget   string
	GroupID       string
	Text          string
	Attachments   []Attachment
	ReceivedAt    time.Time
	ReplyAnchor   string
	IsGroup       bool
	AddressedToMe bool
	Interactive   bool
}

// ReplyTo 基于入站消息构造对应的被动回复出站目标。
func (m InboundMessage) ReplyTo() OutboundTarget {
	return OutboundTarget{
		Channel:     m.Channel,
		TargetID:    m.ReplyTarget,
		GroupID:     m.GroupID,
		IsGroup:     m.IsGroup,
		ReplyAnchor: m.ReplyAnchor,
	}
}

// OutboundTarget 描述一次出站回复或主动推送的路由目标与被动回复锚点。
type OutboundTarget struct {
	Channel     string
	TargetID    string
	GroupID     string
	IsGroup     bool
	ReplyAnchor string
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
	Send(ctx context.Context, target OutboundTarget, text string) error
	SendImage(ctx context.Context, target OutboundTarget, fileName string, data []byte) error
	BeginStream(ctx context.Context, target OutboundTarget) (StreamWriter, error)
}

// ThrottledStream 对单轮回复执行节流合并刷出与单气泡字符上限保护。
// 仅当尚未有任何流式帧被平台接受时，Finish 才回退到全量 Channel.Send，避免产生半截流式与全量重发的双气泡。
type ThrottledStream struct {
	ch        Channel
	target    OutboundTarget
	interval  time.Duration
	maxRunes  int
	parentCtx context.Context

	mu             sync.Mutex
	latest         string
	flushed        string
	dirty          bool
	closed         bool
	degraded       bool
	streamAccepted bool
	writer         StreamWriter

	notify chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

// NewThrottledStream 构造绑定单次回复目标的节流流式输出器；maxRunes<=0 表示不限制单气泡字符数。
func NewThrottledStream(
	ctx context.Context,
	ch Channel,
	target OutboundTarget,
	interval time.Duration,
	maxRunes int,
) *ThrottledStream {
	if interval <= 0 {
		interval = defaultThrottleInterval
	}
	s := &ThrottledStream{
		ch:        ch,
		target:    target,
		interval:  interval,
		maxRunes:  maxRunes,
		parentCtx: ctx,
		notify:    make(chan struct{}, 1),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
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

// Finish 停止后台刷写协程并送达最终文本。
// 若已有流式帧被接受，仅收口当前流式气泡（超限时续发后续分片），绝不向全量 Channel.Send 重发首段。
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

	s.mu.Lock()
	writer := s.writer
	accepted := s.streamAccepted
	flushed := s.flushed
	s.mu.Unlock()

	finalText = strings.TrimSpace(finalText)
	if finalText == "" {
		if accepted && writer != nil && flushed != "" {
			return writer.Finish(ctx, flushed)
		}
		return nil
	}

	if !accepted || writer == nil {
		return s.ch.Send(ctx, s.target, finalText)
	}

	if flushed != "" && strings.HasPrefix(flushed, finalText) {
		finalText = flushed
	}

	if s.maxRunes > 0 && utf8.RuneCountInString(finalText) > s.maxRunes {
		first, rest := splitStreamOverflow(finalText, flushed, s.maxRunes)
		if first == "" {
			return nil
		}
		if err := writer.Finish(ctx, first); err != nil {
			slog.Warn(
				"stream finish failed after accepted frames; skipping duplicate full send",
				"channel", s.ch.Name(),
				"error", err,
			)
			return err
		}
		for _, chunk := range rest {
			if err := s.ch.Send(ctx, s.target, chunk); err != nil {
				return err
			}
		}
		return nil
	}

	if err := writer.Finish(ctx, finalText); err != nil {
		slog.Warn(
			"stream finish failed after accepted frames; skipping duplicate full send",
			"channel", s.ch.Name(),
			"error", err,
		)
		return err
	}
	return nil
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
	if strings.TrimSpace(text) == "" || text == s.flushed {
		s.dirty = false
		s.mu.Unlock()
		return
	}
	if s.maxRunes > 0 && utf8.RuneCountInString(text) > s.maxRunes {
		// 文本已超出单气泡上限：若尚未起流则交由 Finish 走分段 Send，若已起流则暂停增量更新等待 Finish 切分收口。
		s.degraded = true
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
		w, err := s.ch.BeginStream(ctx, s.target)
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
		slog.Warn("stream update failed; stopping stream updates", "channel", s.ch.Name(), "error", err)
		s.markDegraded()
		return
	}
	s.mu.Lock()
	s.flushed = text
	s.streamAccepted = true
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

// splitStreamOverflow 在已有已下发前缀时按单气泡上限切分首片与续片，确保首片完整保留已下发前缀。
func splitStreamOverflow(finalText, flushed string, maxRunes int) (string, []string) {
	if flushed == "" || !strings.HasPrefix(finalText, flushed) {
		chunks := SplitChunks(finalText, maxRunes)
		if len(chunks) == 0 {
			return "", nil
		}
		return chunks[0], chunks[1:]
	}
	flushedRunes := utf8.RuneCountInString(flushed)
	runes := []rune(finalText)
	if len(runes) <= maxRunes {
		return finalText, nil
	}
	cut := maxRunes
	if flushedRunes < maxRunes {
		tailWindow := string(runes[flushedRunes:maxRunes])
		if idx := strings.LastIndex(tailWindow, "\n\n"); idx >= 0 {
			cut = flushedRunes + utf8.RuneCountInString(tailWindow[:idx])
		} else if idx := strings.LastIndex(tailWindow, "\n"); idx >= 0 {
			cut = flushedRunes + utf8.RuneCountInString(tailWindow[:idx])
		}
	}
	first := flushed + strings.TrimRight(string(runes[flushedRunes:cut]), " \t\r\n")
	return first, SplitChunks(string(runes[cut:]), maxRunes)
}
