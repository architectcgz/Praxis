---
archived: true
archived_to: [code-guardrails]
---

# 横切关注点非侵入封装：用装饰器与包装器隔离计时、日志与观测

## 核心思考方式 / 根因

在业务或协议实现中，计时统计、日志记录、链路追踪、指标埋点、限流、缓存和幂等保护等都属于**横切关注点（Cross-Cutting Concerns）**——它们包裹在核心操作的进出边界，却不改变核心操作本身的语义。

常见失误是图省事把横切逻辑直接揉进核心实现函数里：
- **核心逻辑被污染**：原本只负责协议解码或业务计算的类型被迫引入时钟、日志器、监控客户端等无关依赖，主路径被大量埋点与收尾样板淹没；
- **原语无法复用**：计时器或埋点状态被写成某个包内的私有结构，其他模块需要同样能力时只能复制粘贴；
- **职责耦合难以组合**：调用方无法按需开关或叠加能力（例如测试环境想跳过计时/日志，或线上想同时叠加计时 + 指标 + 熔断），只能往核心结构体里不断塞开关字段。

**第一性问题**：这段代码属于核心实现的固有业务语义，还是可以不改动核心实现、仅通过**同接口包装器 / 装饰器**从外侧非侵入叠加的横切能力？

## 落地拆分 / 判断标准

1. **核心实现只保留最小本质职责**
   - 核心实现只依赖完成主职责所必需的端口，不引入时钟、监控、日志或审计等横切依赖；返回值或回调接口只暴露自然结果。
2. **用同接口装饰器或高阶包装函数非侵入增强**
   - 当外围能力仅围绕“调用前、回调中、调用后”工作时，优先通过实现同一接口的薄装饰器（如 `WithTiming(base)`、`WithMetrics(base)`、`WithLogging(base)`）或高阶函数从外部包裹，**不新增平行的请求包装壳，也不侵入修改核心代码**。
   - 若涉及流式或回调类接口（如首包到达耗时），装饰器可直接包装传入的回调函数完成观测，核心流消费逻辑无需感知计时器存在。
3. **跨模块共用的横切原语下沉到基础设施层**
   - 被多个上层模块共同消费的无业务语义原语（如单调秒表 `Span`、结构化日志器、限流器）应沉淀为单一共享原语，避免在每个业务包内各自维护私有副本。
4. **控制装饰器边界，防止过度包装**
   - 仅当横切关注点与核心职责正交、且在接口边界就能完整获取观测信息时才拆为装饰器；若某逻辑强依赖核心内部细粒度状态，或仅仅是无行为的单纯透传，则不要为了形式对称强造空壳包装层。

## 常见反模式

- **把横切埋点硬塞进核心实现**：在纯协议客户端或纯领域服务内部直接创建秒表、写指标、打审计日志，导致核心类型依赖膨胀且每次改观测口径都要动核心文件。
- **靠布尔开关控制横切行为**：在核心结构体上增加 `enableTiming bool`、`enableLogging bool` 字段，在函数内部到处写 `if c.enableTiming { ... }`。
- **各模块复制私有横切原语**：请求层、任务调度层、工具执行层各自私有一份几乎一样的单调秒表实现，字段与精度口径逐渐漂移。

## 正反案例对照

### 案例 1：用同接口装饰器非侵入叠加耗时统计（含流式首包耗时）

**[BAD] 计时逻辑与私有秒表直接耦合在核心流式客户端内部，污染主流程且无法复用**

```go
type StreamClient struct {
	transport Transport
}

func (c StreamClient) Stream(ctx context.Context, req Request, onChunk func(Chunk)) (Result, error) {
	startedAt := time.Now()
	var firstChunkMS int64
	gotFirst := false

	ch, err := c.transport.Open(ctx, req)
	if err != nil {
		return Result{DurationMS: time.Since(startedAt).Milliseconds()}, err
	}
	var out Result
	for chunk := range ch {
		if !gotFirst {
			firstChunkMS = time.Since(startedAt).Milliseconds()
			gotFirst = true
		}
		out.Append(chunk)
		if onChunk != nil {
			onChunk(chunk)
		}
	}
	out.FirstChunkMS = firstChunkMS
	out.DurationMS = time.Since(startedAt).Milliseconds()
	return out, nil
}
```

**[GOOD] 核心客户端零计时依赖；抽共用秒表原语，通过同接口 `WithTiming` 装饰器非侵入包装**

```go
// 核心实现：不引入 time，只专注流消费与结果组装
type Client interface {
	Stream(ctx context.Context, req Request, onChunk func(Chunk)) (Result, error)
}

func (c streamClient) Stream(ctx context.Context, req Request, onChunk func(Chunk)) (Result, error) {
	ch, err := c.transport.Open(ctx, req)
	if err != nil {
		return Result{}, err
	}
	var out Result
	for chunk := range ch {
		out.Append(chunk)
		if onChunk != nil {
			onChunk(chunk)
		}
	}
	return out, nil
}

// 非侵入装饰器：实现同一 Client 接口，外侧拦截首次回调记录首包与总耗时
func WithTiming(base Client) Client { return timedClient{base: base} }

type timedClient struct{ base Client }

func (c timedClient) Stream(ctx context.Context, req Request, onChunk func(Chunk)) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	span := StartSpan()
	res, err := c.base.Stream(ctx, req, func(chunk Chunk) {
		span.FirstResponse()
		if onChunk != nil {
			onChunk(chunk)
		}
	})
	res.Timing = span.End()
	return res, err
}
```

### 案例 2：用中间件/包装函数隔离通用监控与核心业务执行

**[BAD] 在每个具体处理器内部手写相同的开始日志、耗时统计与失败计数**

```go
func (h *OrderHandler) Handle(ctx context.Context, req OrderRequest) (OrderResult, error) {
	start := time.Now()
	h.logger.Info("order start", "id", req.ID)
	res, err := h.createOrder(ctx, req)
	h.metrics.ObserveLatency("create_order", time.Since(start))
	if err != nil {
		h.metrics.IncError("create_order")
		h.logger.Error("order failed", "err", err)
		return OrderResult{}, err
	}
	return res, nil
}
```

**[GOOD] 核心处理器只写业务本身，观测能力通过统一包装器在装配边界一次接入**

```go
type Handler[Req, Resp any] func(ctx context.Context, req Req) (Resp, error)

func WithObservability[Req, Resp any](name string, obs Observer, next Handler[Req, Resp]) Handler[Req, Resp] {
	return func(ctx context.Context, req Req) (Resp, error) {
		span := StartSpan()
		resp, err := next(ctx, req)
		obs.Record(name, span.End(), err)
		return resp, err
	}
}

// 核心业务零观测样板；装配期按需叠加装饰器
handler := WithObservability("create_order", obs, orderService.CreateOrder)
```
