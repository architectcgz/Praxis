---
stage: architecture
scope: universal
triggers:
  - 设计跨模块接口返回值、失败归属、调用前提，或重构调用链错误处理与参数透传
  - 下游对通用 error 做类型断言或错误码分类、结果体含失败字段却另返 error（双通道失败）、对前序查找/解析产物判空、做并发失败优先级归约，或稳定依赖跨层透传
rule: 当下游被迫用判空、类型断言、错误分类或并发归约弥补不确定性时，先核实真实生产方并收窄上游契约、前移失败处理与按生命周期分层持有依赖，不在下游叠防御补丁。
---

# 上游契约收窄与下游防御反向追源

## 根本错因

上游接口按技术惯用法给过宽契约（如一律返回通用 `error`、结果体与 `error` 双通道表达失败、放行未解析空值），却未界定业务上允许发生哪些失败及归谁处理；下游又把既有签名与既有防御代码当成需求存在的证据，只能不断叠加类型断言、判空与并发错误归约，或将不同生命周期的依赖沿调用链逐层透传，使局部模糊扩散成整条链路的复杂度。

## 适用边界

只判断跨模块或跨层接口的返回契约宽度、失败归属、入口前置不变量与生命周期依赖分层。不可信外部输入由谁校验见[校验归属](./validation-boundaries.md)；上游已建立保证后的局部复检见[内部防御](./internal-over-validation.md)；异构载荷解码与互斥数据模型见[类型解析](./type-boundary-parsing.md)；既定上抛错误的边界分类、跨层包装、脱敏、主次错保留与单点日志见[错误契约](../logic/error-protocol.md)；消费方入参最小化与方法纯度见[最小接口](../style/minimal-interface.md)。

**[EXCEPTION]**
- 存在开放的系统级或外部 I/O 故障（如网络、持久化、外层取消）且调用方按通用错误链传播时，返回标准 `error` 是正确契约，不强行收窄为具体错误类型。
- 返回值承载部分已完成产物，同时 `error` 独立表达正交的中止或系统异常、两者语义不重叠时，双返回合理（如批执行返回已完成槽位与外层取消错）。
- 第三方或已冻结的外部公开接口无法改动时，在紧贴边界的适配层一次收窄，禁止让宽契约继续穿透内部多层。

## 审查要点

- **见到下游受苦信号先反查上游**：遇下游对 `error` 做类型断言或错误码分流、对前序查找/解析产物判空、或做并发失败优先级归约，不先优化下游写法，也不把已有防御当成需求证据。核对全部真实生产方并回答四问：**来源**（谁会产出）、**归属**（为何应在本层处理）、**必要性**（上游能否先行收敛）、**消除可能**（能否改签名、挪时机或改所有权根除）。
- **消除双通道失败并按真实结果集定签名**：若返回结构自身已表达业务失败，核实是否仍有必须中止调用方的独立系统错；若无，去掉冗余 `error`。仅当失败集合明确受限且调用方需直接消费结构化错误时，才收窄为具体错误类型。
- **入口不变量在解析/准入处一次确立**：查找失败、未授权或准备失败当场收口，不把 `nil` 或半成品传给执行函数；执行入口直接依赖前置不变量，内部不再重检。
- **按生命周期分层持有依赖并联查相邻契约**：区分应用级稳定依赖、运行/会话级上下文、批次级载体与单次调用独有数据，由所属生命周期载体持有，不沿多层函数签名透传（区分按生命周期内聚的载体与掩盖混杂职责的参数袋）；收窄同一接口中一个方法时，同步审视同接口与相邻阶段方法是否同病相怜。

## 正反例对照

### 例 1：收窄返回契约并前移解析失败，消除下游断言、判空与并发错误归约

前提：批执行器按声明顺序调度多个动作，每个动作的业务失败都编码在 `ActionResult.Failure` 中回流给调用方。核对全部动作实现后证实：执行期不产生需中止整批的系统级存储错，取消由外层 `ctx` 统一驱动；准备阶段仅在参数或准入不合法时返回结构化 `*InputError`。

**[BAD] 上游一律返回通用 `error` 且放行 `nil`，下游被迫写断言、兜底、判空与并发致命错归约**

```go
type Action interface {
	Prepare(raw []byte) (PreparedAction, error) // 宽泛 error 迫使下游猜类型
}

type PreparedAction struct {
	Execute func(context.Context) (ActionResult, error) // ActionResult 已含 Failure，又多一路 error
}

func (e *Executor) executeOne(ctx context.Context, act Action, item Item) (ActionResult, error) {
	if act == nil { // 查找失败未在解析处收敛，下游被迫判空
		return failedResult(ErrNotFound), nil
	}
	prepared, err := act.Prepare(item.Raw)
	if err != nil {
		if inErr, ok := errors.AsType[*InputError](err); ok { // 被迫做类型断言与未分类兜底
			return failedResult(inErr.Code), nil
		}
		return failedResult(ErrUnknown), nil
	}
	res, err := prepared.Execute(ctx)
	if err != nil {
		if isStorageError(err) { // 假想上游会抛系统错，进而逼出并发 hasFatal / pickFatalError
			return ActionResult{}, err
		}
		return failedResult(ErrExecFailed), nil
	}
	return res, nil
}
```

**[GOOD] 同步收紧相邻契约、在解析处收口缺失，下游零类型断言与并发致命错归约**

```go
type Action interface {
	Prepare(raw []byte) (PreparedAction, *InputError) // 失败集合受限且直接消费结构化错误
}

type PreparedAction struct {
	Execute func(context.Context) ActionResult // 执行期业务失败由动作自身收敛进 ActionResult
}

func (e *Executor) runItem(ctx context.Context, item Item) ActionResult {
	act := e.resolve(item.Name)
	if act == nil { // 查找失败在解析处即时收口，不再传入下游
		return failedResult(ErrNotFound)
	}
	return e.executeAction(ctx, act, item)
}

// 前置不变量：act 非空且已具备当前轮次权限，内部不再重检。
func (e *Executor) executeAction(ctx context.Context, act Action, item Item) ActionResult {
	prepared, inErr := act.Prepare(item.Raw)
	if inErr != nil {
		return failedResult(inErr.Code)
	}
	return prepared.Execute(ctx)
}
```

**[EXCEPTION]** 外层批执行器入口 `ExecuteBatch(ctx, req) (BatchResult, error)` 需要同时带回“已完成项的结果槽位”和“外层 `ctx` 取消或审批系统故障”，两者语义正交且不重叠，保留 `(BatchResult, error)` 是合法契约。

### 例 2：按生命周期分层持有依赖，消除稳定依赖与批次状态逐层透传

前提：`Executor` 为应用级单例，每批调用拥有固定的 `runID`、`emit` 回调与审批器，批内包含多次单动作调用。

**[BAD] 批次级状态与单次调用数据揉进大请求结构或沿每层函数重复透传**

```go
type itemRequest struct {
	runID      string
	emit       func(Event)
	authorizer Authorizer
	action     Action
	item       Item
}

func (e *Executor) dispatch(ctx context.Context, runID string, emit func(Event), auth Authorizer, items []Item) {
	for _, item := range items {
		e.runItem(ctx, itemRequest{runID: runID, emit: emit, authorizer: auth, item: item})
	}
}
```

**[GOOD] 应用级依赖归 `Executor`，批次级状态归 `actionBatch`，单次调用只传本次独有数据**

```go
type actionBatch struct {
	executor   *Executor
	runID      string
	emit       func(Event)
	authorizer Authorizer
}

func (b *actionBatch) dispatch(ctx context.Context, items []Item) {
	for _, item := range items {
		act := b.resolve(item.Name)
		if act == nil {
			b.emitResult(item.ID, failedResult(ErrNotFound))
			continue
		}
		b.executeAction(ctx, act, item)
	}
}
```
