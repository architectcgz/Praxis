---
stage: architecture
scope: 可区分进程级旁路观测与按实例隔离能力的应用装配边界
triggers:
  - 为接口实现、纯函数或调用链添加日志（logf/warnf）、计时、指标、追踪、限流等横切关注点
  - 纠结共享横切该用进程级默认门面还是显式依赖注入，或出现 logf/warnf 层层透传并处处判 != nil
rule: 按是否影响业务分流横切：全进程唯一纯观测诊断（如日志）直用标准门面不层层透传与判空；影响行为或按实例隔离的横切用外层装饰器或边界注入。
---

# 横切关注点分流与非侵入封装（门面与装饰器）

## 根本错因

计时统计、诊断日志、链路追踪、指标埋点、限流与缓存等横切关注点与核心业务正交。如果不先区分“纯旁路诊断观测”与“影响行为的边界能力”，常见会引发四类架构退化：
1. **核心实现依赖膨胀**：原本纯净的协议客户端或领域服务被迫引入时钟、日志器、监控客户端等无关依赖，核心路径被埋点与收尾代码淹没；
2. **纯观测横切层层透传与处处判空**：把全进程唯一的诊断日志当成普通业务回调（如 `logf`/`warnf func(...)`）一路穿透多层路由、编解码与纯解析函数签名，并在每个调用点反复写 `if logf != nil`；
3. **横切原语多处复制**：秒表、埋点或限流状态被写成局部私有结构，多个上层模块各自维护一套口径易漂移的副本；
4. **难以组合与按需开关**：想在测试期跳过观测或在生产期叠加多项横切能力时，只能在核心结构体上不断堆叠 `enableTiming`、`enableLog` 等布尔开关。

## 适用边界

只判断横切行为在哪里接入。宿主要求显式传递日志上下文、按租户隔离或审计结果影响提交时，不属于进程级纯观测。不要据此给可嵌入库设置全局处理器。

## 审查要点

检查新增或修改的接口实现、结构体与函数签名，凡涉及日志、计时、指标、追踪、限流、事件或钩子等横切关注点，先按**是否全进程唯一、纯观测且不影响业务分支**分流：

- **分流 1 — 全进程唯一、纯旁路观测、不影响业务分支的诊断横切（不层层注入透传）**：
  - 典型对象：应用级诊断日志、进程级链路追踪与全局指标上报；
  - 仅在启动装配期配置一次全局默认处理器/输出目标（如 Go `slog.SetDefault`、Python `logging` 根配置），内部包直接调用语言标准日志门面（`slog.Info/Warn`、`logging.getLogger(__name__)`）；
  - 严禁把 `logf`/`warnf` 作为参数穿透多层纯函数，严禁在各调用点散落 `if logf != nil`；若确因特定约束采用显式注入，必填依赖直接信任上游不判空，显式可选依赖只在构造期一次性归一为空操作函数（Null Object）。
- **分流 2 — 影响业务行为、存在多实例差异或需会话/请求隔离的横切（绝不做全局单例）**：
  - 典型对象：业务事件总线（`Emitter`）、扩展钩子（`Hooks`）、计时/重试/限流包装器、配置快照、数据库连接；
  - 围绕调用前、回调中、调用后执行的观测或保护逻辑，优先用实现同一接口的薄装饰器（如 `WithTiming(base)`、`WithMetrics(base)`）或高阶包装函数从外部非侵入叠加，或仅在真正消费它的外层边界注入，同样不穿透底层纯函数；
  - 对流式/回调类接口（如测量首包到达耗时），装饰器应通过包裹传入的回调函数完成首次事件观测，核心流消费逻辑无需感知计时器。
- **跨模块共用的横切原语下沉复用**：多个独立模块都要用到的单调秒表、带脱敏与轮转的日志 Handler 等无业务语义原语，统一下沉至底层共享基础设施包。
- **先确认接口边界能完整观测目标行为**：无行为的转发是否有保留价值见[最小接口](../style/minimal-interface.md)。

## 正反例对照

### 例 1：流式与普通调用的耗时统计改用同接口装饰器非侵入叠加

**[BAD] 计时逻辑与私有秒表侵入核心客户端实现，核心代码耦合 `time` 且秒表无法被其他模块复用**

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
// 核心实现：不引入 time，只负责流消费与结果组装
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

// 非侵入装饰器：实现同一接口，包裹首次回调记录首包耗时与总耗时
func WithTiming(base Client) Client { return timedClient{base: base} }

type timedClient struct{ base Client }

func (c timedClient) Stream(ctx context.Context, req Request, onChunk func(Chunk)) (Result, error) {
	span := StartSpan()
	res, err := c.base.Stream(ctx, req, func(chunk Chunk) {
		span.FirstResponse()
		if onChunk != nil {
			onChunk(chunk)
		}
	})
	if res.Attempts > 0 || err == nil {
		res.Timing = span.End()
	}
	return res, err
}
```

### 例 2：通用监控与审计通过高阶包装函数在装配边界接入

**[BAD] 每个具体业务处理器内部重复手写开始日志、耗时埋点与失败计数**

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

**[GOOD] 核心处理器只写业务本身，观测逻辑由统一包装器在装配边界非侵入叠加**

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

handler := WithObservability("create_order", obs, orderService.CreateOrder)
```

### 例 3：进程级纯观测诊断日志直用标准门面，禁止 `logf`/`warnf` 层层透传与处处判空

**[BAD] 诊断日志回调穿透多层路由与纯解析函数签名，并在每个调用点重复判 `!= nil`**

```go
func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	return decodeResponse(body, r.warnf) // 纯解析函数被迫挂上无关的 warnf 参数
}

func decodeResponse(body []byte, warnf func(string, ...any)) (Response, error) {
	usage := decodeUsage(rawUsage, warnf) // 继续向下层透传
	return Response{Usage: usage}, nil
}

func decodeUsage(raw []byte, warnf func(string, ...any)) Usage {
	if err := json.Unmarshal(raw, &u); err != nil {
		if warnf != nil { // 调用点散落 nil 判空
			warnf("ignoring invalid usage: %v", err)
		}
		return Usage{}
	}
	return u
}
```

**[GOOD] 启动装配期统一配置标准日志门面（如 Go `slog.SetDefault` / Python `logging`），纯解析函数零日志透传、零判空**

```go
// 启动装配期（bootstrap）注册带脱敏与轮转的默认 Handler
slog.SetDefault(slog.New(newSanitizingHandler(sink)))

// 内部纯解析函数签名保持纯粹，直接调标准库结构化日志，零参数透传、零 nil 判空
func decodeUsage(raw []byte, protocol string) Usage {
	if err := json.Unmarshal(raw, &u); err != nil {
		slog.Warn("ignoring invalid model usage", "protocol", protocol, "error", err)
		return Usage{}
	}
	return u
}
```

```python
# Python 同理：按模块名取标准 logger，启动期统一配置根 handler，不把 log_fn 当参数层层传递
logger = logging.getLogger(__name__)

def decode_usage(raw: bytes, protocol: str) -> Usage:
    try:
        return parse_usage(raw)
    except ValueError as err:
        logger.warning("ignoring invalid model usage protocol=%s error=%s", protocol, err)
        return Usage()
```
