---
stage: architecture
scope: universal
triggers:
  - 引入锁（Mutex/RWMutex）、原子变量、并发容器、后台协程/线程或通道
  - 声明某类型/组件线程安全，或为未举证并发的内部对象/冻结配置加防御锁
rule: 先查并发需求与资源所有权，优先消除共享；新增同步要证明必要，删除已有同步要证明冗余。
---

# 并发边界收口与反过度并发防御

## 根本错因

面对状态读写或异步流程时，若不先厘清全局执行模型与数据所有权，而按“局部万一会有并发”的防御惯性写代码，会导致三类典型架构退化：
1. **局部防御性乱加锁（并发被害妄想）**：不核实是否真的存在多条并发执行路径，见到结构体就塞入互斥锁/读写锁、原子变量或并发容器，把本属于单线程、单协程或装配期冻结的内部对象伪装成“通用线程安全组件”，既掩盖模糊的所有权，又放大死锁与重入面；
2. **并发职责扩散而非收口到边界**：本可在最外层入口锁或单一事件/会话循环（actor/loop）统一串行化，却任由锁、原子态与防御性深拷贝散落进每一层内部领域对象，形成外层加锁、内层再加锁、读快照还拷贝的层层套娃；
3. **凭空制造无谓并发与脱离场景的过度设计**：把本可同步顺序完成的工作强行拆成后台协程/线程 + 通道 + 等待组 + 取消联动，或为低并发业务套上分段锁、无锁 CAS、双重检查锁定或无脑替换 `RWMutex`，为不存在的吞吐瓶颈引入真实的泄漏、竞态与生命周期维护成本。

## 适用边界

这里只判断并发需求、共享关系与同步归属。若并发复杂性（共享致命错、早停派发、多错优先级归约）源于子任务本不该向调度层上抛致命错误，先看[上游契约](./upstream-contract-narrowing.md)；已确认存在并发时，锁内外顺序、跨步回写与退出排空归[临界区](../logic/critical-sections.md)。

**[EXCEPTION]** 同一个服务方法可被框架并发调用。即使仓库中只有一个注册点，也要查实例复用、调度保证以及关闭、回调路径。不能从直接调用点数量推断串行。

## 审查要点

- **按用途举证**：互斥保护要指出能交错的执行路径、共享对象与冲突操作；通知、限流、汇合或所有权转移则指出等待方、完成方及顺序要求，不强求两条共享写路径。只有证实所有入口都已串行、冻结或不再需要协调，才能判定相应同步冗余。
- **先尝试消除共享**：检查能否按会话、任务或实体隔离所有权，或用不可变快照发布；需要跨实体共同维护的约束不能被拆散。
- **并发收口到极少数外层边界，内部默认单所有权无锁**：优先用单一外层边界锁、单协程消息循环（串行化所有权）或一次性只读快照发布隔离并发；进入已被外层串行化或单所有权封闭的内部领域对象、辅助状态机与局部聚合体后，**严禁再各自加锁、套原子变量或做无端深拷贝**。
- **禁止对无并发可变状态设防**：装配期构建完成即冻结的依赖/配置、发布后只读的快照、单请求/单协程/单 UI 线程生命周期内的局部状态，严禁加锁或原子包装。
- **默认顺序同步，拒绝自我制造并发**：短耗时计算、少量本地顺序操作或调用方立即阻塞等待结果的步骤，直接同步编写；仅当确有真实阻塞 I/O、独立后台生命周期或经证实的并行吞吐需求时才引入并发执行单元，禁止为“看起来异步”凭空拆出后台协程/通道，反手再引入泄漏风险与锁胶水。
- **同步原语按实际业务量级选最简形态**：普通低/中并发场景优先选择单所有权串行化或最简互斥锁（`Mutex`）；严禁脱离实测竞争瓶颈预设分段锁、无锁 CAS、双重检查锁定，或无脑用 `RWMutex` 替代 `Mutex`（无实测“高并发读远多于写”证据时不选用 `RWMutex`，避免写饥饿与升级死锁）。
- **区分目标与现状**：若改成单所有者才可去锁，建议先调整所有权，不能把尚未实施的方案当成当前删锁的依据。

## 正反例对照

### 例 1：并发收口到最外层边界，内部领域对象保持单所有权无锁

**[BAD] 外层控制器已有边界锁，内部领域组件仍出于“局部自保”各自内置读写锁、原子计数并每次拷贝快照**

```go
type StepTracker struct {
	mu    sync.RWMutex
	steps map[string]string
	count atomic.Int64
}

func (t *StepTracker) Record(id, status string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps[id] = status
	t.count.Add(1)
}

func (t *StepTracker) Snapshot() map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return maps.Clone(t.steps) // 仅在已被外层加锁的内部流程消费，无端深拷贝
}

type SessionRuntime struct {
	mu      sync.Mutex
	tracker *StepTracker // 100% 归 SessionRuntime 独占，外层已持锁串行化
}
```

**[GOOD] 已核实所有读写均在同一 `SessionRuntime` 锁内，内部 `StepTracker` 不再单独同步**

前提：调用方只需按键查询，未持有内部映射或跟踪器引用。若需要独立快照，不能用返回内部可变引用代替。

```go
// StepTracker 仅在 SessionRuntime 的单所有权/边界锁内使用，自身零锁、零原子操作
type StepTracker struct {
	steps map[string]string
	count int
}

func (t *StepTracker) Record(id, status string) {
	t.steps[id] = status
	t.count++
}

func (t *StepTracker) Status(id string) string {
	return t.steps[id]
}

type SessionRuntime struct {
	mu      sync.Mutex
	tracker StepTracker
}
```

### 例 2：默认顺序同步，拒绝把简单顺序流程强拆成后台协程与通道

**[BAD] 调用方本就立刻等待结果，却凭空起后台协程 + 通道 + `select`，引入取消后协程失控泄漏**

```go
func LoadTemplates(ctx context.Context, paths []string) ([]Template, error) {
	type loadResult struct {
		items []Template
		err   error
	}
	ch := make(chan loadResult, 1)
	go func() {
		var items []Template
		for _, p := range paths {
			item, err := parseTemplateFile(p)
			if err != nil {
				ch <- loadResult{err: err}
				return
			}
			items = append(items, item)
		}
		ch <- loadResult{items: items}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err() // 后台协程继续失控读盘，且本无并行诉求
	case res := <-ch:
		return res.items, res.err
	}
}
```

**[GOOD] 允许当前文件读取完成后才响应取消，按文件顺序执行**

若契约要求中断正在执行的读取，循环前检查并不够，应核实底层 I/O 的取消能力。

```go
func LoadTemplates(ctx context.Context, paths []string) ([]Template, error) {
	items := make([]Template, 0, len(paths))
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item, err := parseTemplateFile(p)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}
```

### 例 3：冻结只读对象零锁直读，低并发真实共享写只用最简互斥锁

**[BAD] 仅在启动装配期构造、运行期只读的注册表套上读写锁与防重入标志；或低并发状态盲目上分段锁/CAS**

```go
type HandlerRegistry struct {
	mu       sync.RWMutex
	frozen   atomic.Bool
	handlers map[string]Handler
}

func (r *HandlerRegistry) Get(name string) (Handler, bool) {
	r.mu.RLock() // 运行期从未再写入，纯属无并发证据的防御性加锁
	defer r.mu.RUnlock()
	h, ok := r.handlers[name]
	return h, ok
}
```

**[GOOD] 装配完成后安全发布，运行期无锁直读**

前提：传入的映射已转移所有权，调用方和其他别名不再写入，构造完成后才启动读取者。仅保存 `map` 引用不会自动冻结它。

```go
// HandlerRegistry 在装配期经构造器一次性生成，之后只读不改，运行期零锁访问
type HandlerRegistry struct {
	handlers map[string]Handler
}

func NewHandlerRegistry(handlers map[string]Handler) *HandlerRegistry {
	return &HandlerRegistry{handlers: handlers}
}

func (r *HandlerRegistry) Get(name string) (Handler, bool) {
	h, ok := r.handlers[name]
	return h, ok
}
```
