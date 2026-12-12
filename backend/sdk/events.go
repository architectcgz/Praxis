package sdk

import (
	"slices"
	"sync"

	"praxis/core"
)

type subscriber struct{ receive func(core.Event) }

type subscriptions struct {
	mu        sync.Mutex
	closed    bool
	listeners []*subscriber
}

// Subscribe 按注册顺序同步分发只读事件。不同任务可能并发回调；订阅者不得等待当前任务结束。
func (a *App) Subscribe(handler func(core.Event)) func() {
	s := &a.events
	listener := &subscriber{receive: handler}
	s.mu.Lock()
	if !s.closed {
		s.listeners = append(s.listeners, listener)
	}
	s.mu.Unlock()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		s.listeners = slices.DeleteFunc(s.listeners, func(item *subscriber) bool { return item == listener })
		s.mu.Unlock()
	})
}

func (s *subscriptions) emit(event core.Event) {
	s.mu.Lock()
	listeners := slices.Clone(s.listeners)
	s.mu.Unlock()
	for _, listener := range listeners {
		listener.receive(event)
	}
}

func (s *subscriptions) close() {
	s.mu.Lock()
	s.closed = true
	s.listeners = nil
	s.mu.Unlock()
}
