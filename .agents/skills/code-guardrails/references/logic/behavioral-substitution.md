---
stage: logic
scope: universal
triggers:
  - 新增接口实现、协议适配器、包装装饰器或替换底层实现
  - 实现与原契约相比强化前置条件、提前产生副作用、丢失取消/释放能力或原地修改调用方输入
rule: 替换实现或叠加包装后，必须继续接受原契约允许的输入，并守住调用方依赖的结果、副作用、所有权和生命周期保证。
---

# 行为可替换性与契约守恒

## 根本错因

静态类型系统只能检查方法签名和类型兼容，无法验证行为契约。新增接口实现、协议适配器或包装装饰器时，常出现四类破坏可替换性（LSP）的隐蔽违约：
1. **强化前置条件或弱化后置保证**：原接口允许空输入、零值或特定可选回调，新实现却擅自收紧判错；或违背契约承诺的返回非空独立实例、保序交付或关闭保证；
2. **越界产生副作用**：声明为无副作用的只读查询、参数准备（如 `Prepare`）或幂等关闭实现，在调用方预期安全阶段提前修改状态、写盘或发请求；
3. **包装层吞噬或扭曲回调与生命周期**：装饰器或桥接包装重复触发、吞掉或重排流式回调，或把可取消请求、可释放订阅包成丢失取消/退订能力的普通返回值；
4. **破坏输入输出所有权**：契约未声明修改权限，某个实现却原地篡改调用方传入的切片、字典或对象，替换实现后隐蔽污染上游状态。

## 适用边界

只判断替换实现或叠加包装后，既有行为契约是否仍然成立。接口本身能力是否过宽归[最小接口](../style/minimal-interface.md)，单个入口读写语义是否混淆归[操作语义](./operation-semantics.md)，跨端桥接保留请求能力见[跨端契约](../architecture/ipc-contract-boundary.md)，取消信号检查点归属见[取消边界](./cancellation-boundaries.md)。

**[EXCEPTION]** 明确在自身契约中声明改变执行策略的装饰器（如限流器、缓存器、重试器）不要求与底层单次调用完全等价，但仍必须守住未声明改变的承诺（如输入不可变性、错误脱敏与外层取消透传）；原契约明确允许的实现差异不算违约。

## 审查要点

- **核对前置与后置条件**：对比接口注释、已有实现及所有消费方假设，确认新实现没有收紧允许输入范围，也没有放宽返回值完整性、顺序性或错误分类承诺。
- **核对副作用时机**：两阶段协议的准备阶段、只读接口及取消后的清理实现，严禁在契约允许时机之外提前产生外部或共享状态副作用。
- **核对装饰器与适配层保真度**：检查包装器是否完整透传取消信号、关闭/退订句柄、错误语义及回调顺序与次数，不在观测或转换中悄悄吞掉、重排或重复触发事件。
- **核对输入所有权与隔离**：确认实现不会原地修改调用方仍持有的参数对象或共享只读视图，也未将内部可变状态直接暴露成跨调用共享对象（如 `NewArguments` 每次必须返回独立实例）。

## 正反例对照

### 例 1（Go）：接口实现守住准备阶段无副作用与独立实例契约，包装器保真透传回调与取消

前提：`Tool` 接口约定 `NewArguments()` 每次返回独立非 nil 对象、`Prepare()` 仅做校验与冻结且不得产生副作用；流式装饰器需保真转发所有增量并透传取消。

**[BAD] 复用共享参数实例导致并发串扰，`Prepare` 提前落盘，装饰器吞掉最后一次回调并丢失取消**

```go
// 共享同一实例：并发调用相互覆盖解码结果
var sharedArgs = &WriteArgs{}
func (t *WriteTool) NewArguments() any { return sharedArgs }

// 违背 Prepare 无副作用契约：未过审批就先创建目标目录
func (t *WriteTool) Prepare(args any, env Environment) (PreparedCall, error) {
	a := args.(*WriteArgs)
	_ = os.MkdirAll(filepath.Dir(a.Path), 0o755)
	return PreparedCall{Execute: func(ctx context.Context) (ToolResult, error) { return writeFile(ctx, a) }}, nil
}

// 装饰器篡改生命周期：改用 context.Background() 丢弃上游取消
func (d *TimedClient) Stream(ctx context.Context, req Request, onDelta func(Delta)) (Response, error) {
	return d.base.Stream(context.Background(), req, onDelta)
}
```

**[GOOD] 每次返回独立参数实例，副作用严格留在 `Execute`，装饰器原样透传 `ctx` 与回调**

```go
func (t *WriteTool) NewArguments() any { return &WriteArgs{} }

func (t *WriteTool) Prepare(args any, env Environment) (PreparedCall, error) {
	a := *args.(*WriteArgs)
	if err := validateWriteArgs(a, env); err != nil {
		return PreparedCall{}, err
	}
	return PreparedCall{
		Execute: func(ctx context.Context) (ToolResult, error) {
			if err := os.MkdirAll(filepath.Dir(a.Path), 0o755); err != nil {
				return ToolResult{}, err
			}
			return writeFile(ctx, a)
		},
	}, nil
}

func (d *TimedClient) Stream(ctx context.Context, req Request, onDelta func(Delta)) (Response, error) {
	span := StartSpan()
	resp, err := d.base.Stream(ctx, req, onDelta)
	resp.Timing = span.End()
	return resp, err
}
```

### 例 2（TypeScript）：适配包装保留取消与退订契约，不把可清理订阅降级为裸 Promise/空返回

前提：底层订阅函数返回 `unsubscribe: () => void` 清理句柄；调用方在组件卸载或重连时依赖该句柄释放监听。

**[BAD] 适配器吞掉底层返回的退订函数，替换后调用方无法释放订阅**

```ts
export function subscribeSession(sessionId: string, onEvent: (ev: SessionEvent) => void): () => void {
    rawBus.on(sessionId, onEvent) // 丢失 rawBus.on 返回的退订句柄
    return () => {}               // 表面签名一致，实际退订失效导致内存与重复回调泄漏
}
```

**[GOOD] 包装器忠实转接并释放底层退订句柄，保持幂等清理保证**

```ts
export function subscribeSession(sessionId: string, onEvent: (ev: SessionEvent) => void): () => void {
    const off = rawBus.on(sessionId, onEvent)
    let disposed = false
    return () => {
        if (disposed) return
        disposed = true
        off()
    }
}
```
