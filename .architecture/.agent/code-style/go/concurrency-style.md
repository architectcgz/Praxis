# Go 并发与生命周期规范

本文约定 Go 项目的通用并发设计与资源生命周期准则。核心理念是**技术从需求中来**：先分析真实并发场景与业务语义，再决定是否需要同步、选无锁还是选锁，最后落到与需求匹配的最小实现。

---

## 1. 动手前的 5 步需求分析

在写下第一把锁或第一个 `go` 之前，先按顺序回答 5 个问题：

1. **真实并发场景与业务预期是什么？**
   - 是单流程顺序执行、启动冻结后只读，还是确实存在多协程同时读写同一状态？
   - 发生并发冲突时，业务想要什么结果？（互不影响 / 拒绝后来者 / 后来者取消前者 / 排队串行 / 合并去重？）
2. **是否真的需要锁？有没有更自然的无锁设计？**
   - **所有权隔离 + 不可变快照（最优先）**：如果每个实体或任务只需持有自己的不可变副本、仅在自身显式刷新时替换，就彻底消除共享写竞争，无需加锁；
   - **只读快照原子替换**：读多写少且读路径无需跨字段事务时，用不可变结构体 + `atomic.Pointer[T]` 实现无锁读；
   - **借用底层原子能力**：文件系统独占创建（`O_CREATE | O_EXCL`）、数据库唯一约束与事务等，直接由底层保证原子性，不在应用层画蛇添足；
   - 只有当共享可变状态无法合理消除、且业务需要协调并发写时，才引入锁。
3. **锁的粒度与所有权边界如何划定？**
   - **不过粗**：不把无关实体或网络/磁盘 I/O 塞进同一把全局大锁；
   - **不过细**：共同维护同一个不变量的关联字段或索引，必须由同一把锁保护，避免多锁嵌套导致死锁；
   - **唯一所有者**：互斥标记与锁归资源所有者统一管理，不在多个入口各自维护互不可见的忙碌状态。
4. **选择最匹配的同步原语**
   - 保护内存状态机与短临界区 → `sync.Mutex`（默认首选，简单清晰）；
   - 高频读、极低频写且不适合整体替换快照 → `sync.RWMutex`；
   - 所有权转移、信号通知、有界流水线 → `channel`、`errgroup.Group`；
   - 跨 I/O 协调同一资源 → 锁内占状态标记 + 锁外 I/O + 复核捕获实例或版本号防 TOCTOU。
5. **验证生命周期闭合**
   - 谁启动协程、谁负责取消、谁负责等待退出（杜绝孤儿 goroutine）；
   - 正常、报错、取消、超时分支是否都能释放锁与状态标记；
   - 停机时已受理写操作是否排空，长生命周期缓存或连接池是否有淘汰上限。

---

## 2. 标准代码范式

### 2.1 首选无锁：所有权隔离与 `atomic.Pointer` 只读快照

```go
type RuntimeConfig struct {
	MaxWorkers int
	Timeout    time.Duration
}

// ConfigHolder 读路径完全无锁；每次更新构造新不可变对象并原子替换指针。
type ConfigHolder struct {
	current atomic.Pointer[RuntimeConfig]
}

func (h *ConfigHolder) Snapshot() *RuntimeConfig {
	return h.current.Load()
}

func (h *ConfigHolder) Replace(next *RuntimeConfig) {
	h.current.Store(next)
}
```

### 2.2 锁外等待 + 捕获实例引用防 TOCTOU（跨步关闭与删除）

当业务需要覆盖“等待在途任务退出 → 删除持久化数据 → 清理内存表”全程时，不在持锁期间等待或做 I/O，而是用唯一状态标记占住准入边界，并在最后核对最初捕获的实例指针：

```go
func (m *Manager) Delete(ctx context.Context, id string) error {
	m.mu.Lock()
	if m.closing[id] {
		m.mu.Unlock()
		return ErrConflict
	}
	// 用同一标记覆盖关闭到删除全过程，阻止并发 Open 在间隙插队。
	m.closing[id] = true
	captured := m.items[id]
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.closing, id)
		m.mu.Unlock()
	}()

	if captured != nil {
		if err := captured.Close(ctx); err != nil {
			return err
		}
	}
	if err := m.store.Delete(ctx, id); err != nil {
		return err
	}

	// 只移除最初捕获的那个实例，防止误删间隙中可能重建的新实例。
	m.mu.Lock()
	if m.items[id] == captured {
		delete(m.items, id)
	}
	m.mu.Unlock()
	return nil
}
```

### 2.3 必须跨 I/O 修改同一共享对象时的乐观版本校验（CAS）

当确实存在多个写入方并发更新同一条共享记录、且准备计算必须在锁外完成时，通过版本号防止旧版本覆写新版本：

```go
func (s *DocumentStore) Update(ctx context.Context, id string, edit func(Document) (Document, error)) error {
	s.mu.Lock()
	current, ok := s.docs[id]
	s.mu.Unlock()
	if !ok {
		return ErrNotFound
	}

	// 锁外执行耗时转换或校验。
	updated, err := edit(current)
	if err != nil {
		return err
	}

	// 写回前核对版本号，发现期间已被他人修改则拒绝覆盖。
	s.mu.Lock()
	defer s.mu.Unlock()
	latest, ok := s.docs[id]
	if !ok {
		return ErrNotFound
	}
	if latest.Version != current.Version {
		return ErrConflict
	}
	updated.Version = latest.Version + 1
	s.docs[id] = updated
	return nil
}
```

### 2.4 结构化停机排空与 `context.Context` 边界

- `ctx` 作为首参传递，不塞进长生命周期结构体；每次 `WithCancel` / `WithTimeout` 紧跟 `defer cancel()`。
- 前台入口不得普遍使用 `context.WithoutCancel(ctx)`；仅明确需要独立落盘的收尾动作才派生带时限的独立上下文，且必须登记进停机等待组。
- 在同一个 `mu` 下检查 `closed` 并执行 `wg.Add(1)`，避免 `Add` 与 `Wait` 竞态。

```go
func (a *App) SubmitWrite(ctx context.Context, fn func(context.Context) error) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return ErrClosed
	}
	a.wg.Add(1)
	a.mu.Unlock()
	defer a.wg.Done()

	return fn(ctx)
}

func (a *App) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	a.mu.Unlock()

	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return a.store.Close()
}
```

### 2.5 有界资源、缓存淘汰与幂等 `Close`

- 替换长生命周期客户端或连接池后，及时对被淘汰的旧客户端调用 `CloseIdleConnections()`（不强杀在用连接，也不无限累积旧对象）。
- 退出清理循环遇 `ctx.Err() != nil` 立即停止遍历，保留此前错误，不继续空转。
- `Close()` 必须幂等，仅关闭仍持有的句柄。

---

## 3. 明确禁止的反模式

- **无并发加锁**：启动装配期冻结的依赖、不可变只读对象、单协程顺序生命周期的局部状态严禁加锁。
- **持锁执行阻塞操作**：持有业务锁期间禁止磁盘 I/O、网络请求、等待子协程或同步调用未知外部回调。
- **发射孤儿 goroutine**：禁止启动无人取消、无人等待汇合的后台协程。
- **锁外等待后按 ID 盲删/盲覆盖**：禁止省略捕获指针比对或版本号检查。

---

## 4. 编码与评审自检清单

- [ ] 是否先分析了真实并发场景与冲突预期，确认无法通过所有权隔离或不可变快照更干净地解决？
- [ ] 同一个不变量的关联状态是否归唯一所有者并用同一把锁保护，没有嵌套多锁或持锁 I/O？
- [ ] 跨 I/O 的关闭/删除或并发修改是否用准入标记、捕获引用或版本号堵住了 TOCTOU？
- [ ] 所有后台协程与已受理写操作是否都有明确的取消路径，并纳入优雅停机等待范围？
- [ ] 缓存、连接池和退出清理循环是否具备淘汰上界与超时止损，资源 `Close()` 是否幂等？
