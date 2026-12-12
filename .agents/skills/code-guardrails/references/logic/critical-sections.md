---
stage: logic
scope: universal
triggers:
  - 已有并发下修改共享状态、跨锁等待、关闭句柄或排空后台任务
  - 慢调用结束后按旧标识回写、取消与关闭交错、持业务锁等待回调
rule: 同一不变量的检查和更新必须协调；锁外等待后不能误写替代实例，资源释放要覆盖所有出口。
---

# 临界区、锁外等待与资源回收

## 根本错因

持业务锁等待外部操作，可能阻塞无关实体或导致重入死锁。直接解锁又会打开时间窗口：旧请求开始 → 原实例被关闭、同名实例重建 → 旧结果误写新实例。

## 适用边界

这里只判断已有并发下的执行顺序。是否需要同步见[并发所有权](../architecture/concurrency-boundaries.md)；单线程也会发生的落盘失败见[文件持久化](./file-persistence.md)。

**[EXCEPTION]** 专为同一资源顺序写入而设的串行机制可能必须覆盖 I/O。先核对是否保护提交顺序、谁在等待、能否重入，不可机械移出；也不要因此让全局业务锁阻塞其他实体。

## 审查要点

- 画出两个实际执行路径的时间线。共同维护一个不变量的字段应协调更新，检查是否误复制同步对象或嵌套同粒度锁；同生命周期本身不是共锁理由。
- 在业务锁内完成准入和占位，锁外执行慢调用；回写时核对捕获实例、代次或不可替换保证。不要在状态不明时简单移动解锁位置。
- 逐一跟踪成功、失败、取消和关闭：谁停止接收、等待在途任务、排空或放弃队列、释放句柄和撤销占位？等待时不能持有完成方需要的锁。

## 正反例对照

### 例 1：同一运行状态锁内占位、锁外执行慢 I/O

**[BAD] 外层锁套内层句柄锁，且持双锁执行上游网络请求**

```go
func (s *Service) Run(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	sess.mu.Lock() // 1:1 同生命周期资源套双层互斥锁
	defer sess.mu.Unlock()
	resp, err := s.httpClient.Do(ctx, req) // 持业务锁做网络 I/O，阻塞全服务
	// ...
}
```

**[GOOD] 锁内占位，锁外调用，回写时核对实例**

前提：会话按指针保存，重建使用新实例；同一实例一次只允许一项在途操作，关闭会摘除实例。外部调用只消费独立请求，返回已释放底层资源的结果。

```go
func (s *Service) Run(ctx context.Context, id string) error {
	s.mu.Lock()
	sess := s.sessions[id]
	if sess == nil || sess.running {
		s.mu.Unlock()
		return ErrUnavailable
	}
	sess.running = true
	req := sess.snapshotRequest()
	s.mu.Unlock()

	result, err := s.fetch(ctx, req)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.running = false
	if err != nil {
		return err
	}
	if s.sessions[id] != sess {
		return ErrSessionClosed
	}
	sess.result = result
	return nil
}
```
