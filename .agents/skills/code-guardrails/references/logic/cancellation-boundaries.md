---
stage: logic
scope: universal
triggers:
  - 编写跨层传递 context.Context、AbortSignal、CancellationToken 或 Python asyncio/CancelScope 取消信号的调用链
  - 在薄路由、装饰器、透传函数入口条件反射重复写 ctx.Err() / throwIfAborted() / is_cancelled()，或在长循环/局部超时/竞态处漏查或误吞取消
rule: 查明取消信号能传到哪里、何时生效；在真实中断点检查，避免在纯透传层重复设卡。
---

# 取消信号透传与检查点归属

## 根本错因

取消信号（Go `context.Context`、TypeScript `AbortSignal`、Python `asyncio.CancelledError` / `anyio.CancelScope` / `threading.Event`、Rust/C# `CancellationToken`）的常见误用呈两极分化：

1. **条件反射层层设卡**：见到函数签名带 `ctx` / `signal` / `cancel_token`，不管该函数是不是纯薄路由、透传包装或装饰器，第一行一律贴上 `if ctx.Err() != nil` / `signal.throwIfAborted()`。同一条微秒级同步调用链里连续检查四五遍，既制造视觉噪音，又让人误以为不写入口检查就会漏取消（实际上底层 `http.Client.Do`、`fetch`、`await` 原语本就会检查）。
2. **该拦截或分流的真实边界反倒失守**：在真正产生状态变更/副作用/记账前、纯 CPU 批处理循环内、局部超时与外层取消并存的收口处，或 `select` 多路同时就绪的竞态点上缺少取消检查，或者在 `except` / 错误包装里把外层取消吞成普通重试错误，导致已取消任务继续产生副作用、浪费重试或假死。

## 适用边界

这里只判断信号传播和取消时机。取消后的资源归还见[临界区](./critical-sections.md)，对外错误表达见[错误契约](./error-protocol.md)。不能假设任何带 `ctx` 的包装、普通文件读写或 `await` 都会中断底层工作。

## 审查要点

先核实底层是否实际接收并观察该信号。能直接透传且没有独立副作用的薄层不重复设卡；不能中断的步骤要说明响应延迟。重点检查以下节点：

1. **动状态、产生副作用或记账之前（一次即可）**：往下走会修改共享状态、写盘、发事件、弹人工确认或递增尝试/计时统计（如重试循环开启下一轮、单次请求决定是否计入 `Attempts = 1`、登记待审批单）时，在动作之前检查一次，避免区分不了“发前已取消”与“发后中途取消”或留下残余副作用。
2. **纯 CPU / 非 I/O 批处理循环的迭代检查点**：纯内存循环（如逐帧解码、分块摘要、批量文件处理、Python 同步循环）不会自动挂起响应取消，在每轮循环开头显式检查一次取消信号。
3. **区分“外层取消”与“局部超时 / 下游普通报错”的收口处**：当逻辑内部派生了更短的局部超时（如 Go `context.WithTimeoutCause`、Python `asyncio.timeout`、TS `AbortSignal.timeout` + `AbortSignal.any`），或底层网络/流错误需要分类时，优先核对外层取消信号，确保外层取消立即向上终止，绝不被归类成可重试故障或保守降级。
4. **多路就绪时取消优先**：收到结果后复核已可见的取消。检查与提交之间仍可能发生取消；若要求两者严格互斥，必须由同一状态转换决定先后，不能靠多查一次信号实现。

**重点拦截反模式**：
- 纯薄路由、透传层、无副作用装饰器（如 `Router`、`timedClient`）入口重复写 `if ctx.Err() != nil` / `signal.throwIfAborted()`；
- 同一函数入口查完取消，紧接着进入 `for` 循环首行立刻又查一遍（且中间无耗时或昂贵资源分配）；
- Python 中用宽泛捕获（`except BaseException`）或异步清理吞掉 `asyncio.CancelledError` 后未重新抛出，或将外层取消误判为局部 `TimeoutError` 继续降级/重试。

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
