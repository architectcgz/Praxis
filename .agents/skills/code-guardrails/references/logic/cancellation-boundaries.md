---
stage: logic
scope: universal
triggers:
  - 编写跨层传递 context.Context、AbortSignal、CancellationToken 或 Python asyncio/CancelScope 的调用链与局部子超时
  - 薄透传层重复查取消、长循环/竞态漏查、底层提前把调用方 ctx.Err() 转业务码，或自派生局部超时裸漏 DeadlineExceeded
rule: 取消信号在真实中断点检查而不由薄层重复设卡；调用方取消透传至所属生命周期边界唯一转码，自派生局部超时就地隔离不外泄。
---

# 取消信号透传、检查点与超时错误边界

## 根本错因

取消信号（Go `context.Context`、TS `AbortSignal`、Python `asyncio.CancelledError`/`CancelScope`、Rust/C# `CancellationToken`）的常见误用有三类：
1. **薄层条件反射设卡**：纯路由、装饰器或透传入口重复写 `ctx.Err()` / `throwIfAborted()`，制造噪音却不消除真实盲区；
2. **真实中断点失守**：状态变更/副作用/记账前、纯 CPU 批处理循环或 `select` 多路就绪竞态漏查，或在异常捕获中吞掉外层取消；
3. **取消/超时错误归属越界**：低层基础设施擅自把调用方 `ctx.Err()` 译为请求/运行错误码（同一组件在启动、请求、关闭期语义不同，造成错误码分裂）；反过来，本层自派生的局部子超时却把子 `DeadlineExceeded` 裸漏给外层，被上层误判为整个调用超时。

## 适用边界

只判断取消信号的传播、检查点以及调用方取消与自派生子超时的错误归属边界。取消后的资源回收见[临界区](./critical-sections.md)；非取消类的错误分类、跨层包装、脱敏、主次错保留与日志归属见[错误契约](./error-protocol.md)。不能假设任何带 `ctx` 的包装、普通文件读写或 `await` 都会中断底层工作。

## 审查要点

先核实底层是否实际观察该信号；无副作用薄层直接透传不重复设卡，不可中断步骤说明响应延迟。重点核对：

1. **副作用与记账前检查一次**：修改共享状态、写盘、发事件、人工确认或递增尝试/计时统计前检查一次，避免残留副作用或混淆“发前已取消”与“中途取消”。
2. **纯 CPU / 同步批处理循环迭代检查**：不自动挂起的内存循环（逐帧解码、分块摘要、批量文件处理）在每轮开头显式查取消。
3. **调用方 `ctx.Err()` 归所属生命周期边界唯一转码**：底层/仓储/协议/通用辅助层严禁将调用方 `ctx.Err()` 提前翻译为 `ErrRequestCanceled`/`ErrRequestTimeout` 等业务码，须原样透传（或 `fmt.Errorf("...: %w", ctx.Err())`）至唯一拥有该 `ctx` 语义的请求/运行/启动/关闭边界统一转码。
4. **自派生局部子超时就地隔离且外层取消优先**：本层派生短超时（如 Go `WithTimeoutCause`、Python `asyncio.timeout`、TS `AbortSignal.timeout` + `AbortSignal.any`）时，收口处先查外层取消并立即上抛（绝不降级/重试）；确认仅局部超时触发后，必须就地转为专属错误或哨兵，严禁将子 `context.DeadlineExceeded` 裸漏给外层混淆调用方超时。
5. **多路就绪时取消优先**：`select` 收到结果后复核已可见取消；若要求严格互斥，必须由同一状态转换决定先后而非多查一次信号。

**重点拦截反模式**：
- 薄路由/无副作用装饰器重复查取消，或入口查完紧接循环首行再查（中间无耗时/分配）；
- 存储/工具层把 `ctx.Err()` 提前包成 `ErrRequestTimeout` 且丢弃底层诊断错，或子超时直接返回裸 `childCtx.Err()`；
- Python 用 `except BaseException` 吞掉 `CancelledError`，或把外层取消当局部 `TimeoutError` 降级/重试。

## 正反例对照

### 例 1（Go）：多层请求链路仅在业务边界与循环点检查，薄封装直接透传

**[BAD] 同步调用链每一层入口条件反射重复写 `ctx.Err()`，连薄路由与计时装饰器都在设卡**

```go
// Retry -> timedClient -> client -> Router -> protocol -> http.Client.Do
func (c timedClient) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil { // 冗余：未改状态，下面马上调 base.Complete
		return Response{}, err
	}
	span := StartSpan()
	resp, err := c.base.Complete(ctx, req)
	if resp.Attempts > 0 || err == nil {
		resp.Timing = span.End()
	}
	return resp, err
}

func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil { // 冗余：纯查表分派层，零 I/O 零记账
		return Response{}, err
	}
	protocol, err := r.resolveProtocol(req.Model)
	if err != nil {
		return Response{}, err
	}
	return protocol.Complete(ctx, req)
}
```

**[GOOD] 仅在重试循环、计入 `Attempts` 的单次尝试边界、流循环与取消归类收口处检查，薄层纯透传**

```go
// 薄装饰器与薄路由零取消检查，直接透传 ctx
func (c timedClient) Complete(ctx context.Context, req Request) (Response, error) {
	span := StartSpan()
	resp, err := c.base.Complete(ctx, req)
	if resp.Attempts > 0 || err == nil {
		resp.Timing = span.End()
	}
	return resp, err
}

func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	protocol, err := r.resolveProtocol(req.Model)
	if err != nil {
		return Response{}, err
	}
	return protocol.Complete(ctx, req)
}

// 真正有业务语义的边界（决定是否发起本次尝试并计入 Attempts: 1）保留一次检查
func (c client) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	raw, err := c.provider.Complete(ctx, req)
	return Response{Text: raw.Text, Attempts: 1}, err
}
```

### 例 2（Python）：异步薄层直接 `await` 透传，区分外层取消与局部超时，批处理循环设检查点

**[BAD] 薄转发层手写取消检查；局部超时捕获误吞外层 `CancelledError`；纯 CPU 批处理不查取消**

```python
async def route_complete(client, req, cancel_event):
    if cancel_event.is_set():  # 冗余：薄路由层，直接 await 透传即可
        raise asyncio.CancelledError()
    return await client.complete(req)

async def evaluate_with_fallback(client, req):
    try:
        async with asyncio.timeout(60):
            return await client.complete(req)
    except BaseException:  # 危险：把外层任务取消（CancelledError）也吞掉并降级继续执行
        return fallback_to_manual()

def process_chunks_sync(chunks, cancel_event):
    return [heavy_parse(c) for c in chunks]  # 纯 CPU 长循环永不响应取消
```

**[GOOD] 异步薄层直接透传；仅捕获 `TimeoutError` 等业务异常不吞 `CancelledError`；同步长循环按迭代检查**

```python
async def route_complete(client, req):
    return await client.complete(req)

async def evaluate_with_fallback(client, req):
    try:
        async with asyncio.timeout(60):
            return await client.complete(req)
    except (TimeoutError, ProviderError):
        # CancelledError 继承自 BaseException 而非 Exception，自然向上传播不被降级吞掉
        return fallback_to_manual()

def process_chunks_sync(chunks, cancel_event):
    out = []
    for chunk in chunks:
        if cancel_event.is_set():
            raise CancelledError("batch canceled")
        out.append(heavy_parse(chunk))
    return out
```

### 例 3（并发竞态）：高风险审批等 `select` 收到结果后复核取消优先

**[BAD] `select` 同时就绪时随机选中放行分支，给已取消的任务执行高风险操作**

```go
select {
case approved := <-decisionCh:
	return Outcome{Approved: approved}, nil
case <-ctx.Done():
	return Outcome{}, ctx.Err()
}
```

**[GOOD] 放行分支复核 `ctx.Err()`，处理两个分支同时就绪时已经可见的取消**

```go
select {
case approved := <-decisionCh:
	if approved && ctx.Err() != nil {
		return Outcome{}, ctx.Err()
	}
	return Outcome{Approved: approved}, nil
case <-ctx.Done():
	return Outcome{}, ctx.Err()
}
```

### 例 4（Go）：调用方 `ctx.Err()` 透传至生命周期边界，自派生局部子超时就地隔离

前提：`RecordStore` 同时被启动恢复、RPC 请求和优雅关闭复用，自身不拥有调用方 `ctx` 的业务语义；`summarizeWithBudget` 在外层 `parentCtx` 内为摘要步骤单独派生 15 秒子超时，且上层入口会对未分类的 `context.DeadlineExceeded` 判定为整个请求超时。

**[BAD] 底层仓储提前把调用方 `ctx.Err()` 译为请求错误码，且子超时步骤把子 `DeadlineExceeded` 裸漏给外层**

```go
// 错误 1：底层存储不拥有请求生命周期语义，却抢先翻译调用方 ctx.Err()，还丢弃了驱动原始错误
func (s *RecordStore) Find(ctx context.Context, id string) (Record, error) {
	rec, err := s.db.QueryRecord(ctx, id)
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return Record{}, NewError(ErrRequestTimeout, nil, ctx.Err())
			}
			return Record{}, NewError(ErrRequestCanceled, nil, ctx.Err())
		}
		return Record{}, s.mapDBError(err)
	}
	return rec, nil
}

// 错误 2：自派生子超时直接透传含子 context.DeadlineExceeded 的错误，外层会误判为整个请求超时
func (c *Summarizer) summarizeWithBudget(parentCtx context.Context, prompt string) (string, error) {
	subCtx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()
	return c.model.Complete(subCtx, prompt)
}
```

**[GOOD] 底层原样透传调用方 `ctx.Err()` 由唯一边界转码；自派生子超时先判外层取消再就地转专属错并阻断 `DeadlineExceeded` 外泄**

```go
var errSummaryBudget = errors.New("summary step timeout")

// 正确 1：底层仓储透传调用方 ctx.Err()（驱动未包裹 ctx.Err() 时用 %w 保 ctx.Err()、%v 留痕驱动错误）
func (s *RecordStore) Find(ctx context.Context, id string) (Record, error) {
	rec, err := s.db.QueryRecord(ctx, id)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(err, ctxErr) {
				return Record{}, fmt.Errorf("find record: %w", err)
			}
			return Record{}, fmt.Errorf("find record: %w (driver: %v)", ctxErr, err)
		}
		return Record{}, s.mapDBError(err)
	}
	return rec, nil
}

// 正确 2：外层取消绝对优先；仅子预算超时时就地转为专属错误并用 %v 隔离 subCtx 的 DeadlineExceeded
func (c *Summarizer) summarizeWithBudget(parentCtx context.Context, prompt string) (string, error) {
	subCtx, cancel := context.WithTimeoutCause(parentCtx, 15*time.Second, errSummaryBudget)
	defer cancel()

	text, err := c.model.Complete(subCtx, prompt)
	if err != nil {
		if parentErr := parentCtx.Err(); parentErr != nil {
			if errors.Is(err, parentErr) {
				return "", fmt.Errorf("summarize: %w", err)
			}
			return "", fmt.Errorf("summarize: %w (cause: %v)", parentErr, err)
		}
		if errors.Is(context.Cause(subCtx), errSummaryBudget) {
			return "", NewError(ErrSummaryTimeout, nil, fmt.Errorf("summary budget exceeded: %v", err))
		}
		return "", fmt.Errorf("summarize: %w", err)
	}
	return text, nil
}

// 仅在唯一拥有该 ctx 语义的顶层请求/运行边界做一次转码
func mapRequestContextError(err error) error {
	if _, ok := errors.AsType[*AppError](err); ok { // 已有结构化错误码则直接放行
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewError(ErrRequestTimeout, nil, err)
	}
	if errors.Is(err, context.Canceled) {
		return NewError(ErrRequestCanceled, nil, err)
	}
	return err
}
```

**[EXCEPTION]** 顶层 RPC/HTTP/SDK 入口或运行控制器本身就是调用方 `ctx` 的唯一语义归属者，在该边界将 `ctx.Err()` 统一映射为 `ErrRequestTimeout` / `ErrRequestCanceled`（或运行级取消码）是预期行为；同理，若某入口派生超时正是为了执行与调用方约定的总请求超时预算，则在该边界映射为 `ErrRequestTimeout` 合理，不属子超时泄漏。
