package platform

import (
	"time"

	"praxis/core"
)

// Span 使用单调时钟测量单次操作的首次响应与总耗时，仅在单协程内顺序调用。
// Snapshot 与 End 均返回只读 *core.Timing 副本，不会原地修改已发布的耗时指针。
type Span struct {
	startedAt       time.Time
	startedMono     time.Time
	finishedAt      time.Time
	durationMS      int64
	firstResponseMS int64
	hasFirst        bool
	finished        bool
}

// StartSpan 以当前 UTC 墙钟时间与单调时钟启动一个新的计时 Span。
func StartSpan() *Span {
	now := time.Now()
	return &Span{
		startedAt:   now.UTC(),
		startedMono: now,
	}
}

// FirstResponse 记录首个有效响应到达的单调耗时；重复调用或结束后调用为空操作。
func (s *Span) FirstResponse() {
	if s == nil || s.finished || s.hasFirst {
		return
	}
	s.firstResponseMS = max(int64(0), time.Since(s.startedMono).Milliseconds())
	s.hasFirst = true
}

// End 结束计时并返回只读耗时快照；重复调用返回已冻结的同一份数值副本。
func (s *Span) End() *core.Timing {
	if s == nil {
		return nil
	}
	if !s.finished {
		s.durationMS = max(int64(0), time.Since(s.startedMono).Milliseconds())
		s.finishedAt = time.Now().UTC()
		s.finished = true
	}
	return s.Snapshot()
}

// Snapshot 返回当前计时状态的只读 *core.Timing 副本，可供运行中进度事件安全发布。
func (s *Span) Snapshot() *core.Timing {
	if s == nil {
		return nil
	}
	return &core.Timing{
		StartedAt:       s.startedAt,
		FinishedAt:      s.finishedAt,
		DurationMS:      s.durationMS,
		FirstResponseMS: s.firstResponseMS,
	}
}
