package platform

import (
	"time"

	"praxis/core"
)

// Span 使用单调时钟测量单次操作的首字响应与总耗时，仅在单协程内顺序调用。
type Span struct {
	startedMono     time.Time
	totalMS         int64
	firstResponseMS int64
	hasFirst        bool
	finished        bool
}

// StartSpan 以当前单调时钟启动一个新的计时 Span。
func StartSpan() *Span {
	return &Span{
		startedMono: time.Now(),
	}
}

// FirstResponse 记录首个有效响应到达的单调耗时；重复调用或结束后调用为空操作。
func (s *Span) FirstResponse() {
	if s.finished || s.hasFirst {
		return
	}
	s.firstResponseMS = max(int64(0), time.Since(s.startedMono).Milliseconds())
	s.hasFirst = true
}

// End 结束计时并返回只读耗时值；重复调用返回已冻结的同一份数值。
func (s *Span) End() core.Timings {
	if !s.finished {
		s.totalMS = max(int64(0), time.Since(s.startedMono).Milliseconds())
		s.finished = true
	}
	return s.snapshot()
}

func (s *Span) snapshot() core.Timings {
	return core.Timings{
		TTFTMS:  s.firstResponseMS,
		TotalMS: s.totalMS,
	}
}
