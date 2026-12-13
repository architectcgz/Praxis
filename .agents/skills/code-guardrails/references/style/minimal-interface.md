---
stage: style
scope: universal
triggers:
  - 增删导出符号、接口、方法参数、初始化步骤，或拆分私有辅助函数与文件粒度
  - 存在零调用方预留、空壳转发、固定值占位参数、过宽胖接口/胖对象依赖或碎片化微型文件
  - 辅助函数参数列表膨胀、混入非本职责副作用或间接依赖，或局部状态外泄到外层再传回
rule: 接口与方法须守住单一职责与最小能力边界，只接收本职责必需的参数与依赖，不以打包结构体掩盖职责混杂。
---

# 接口最小化、能力隔离与清死代码

## 根本错因

三类常见惯性会把接口与方法签名拖向脆弱和臃肿：
1. **为假想未来或形式对称留冗余**：保留零调用方导出符号、仅做转发/别名的空壳层、调用方永远传固定值的占位参数、未读取即被覆盖的冗余初始化，以及把几十行以内的错误常量或零星工具拆成大量微型文件，制造持续维护噪音并误导后续开发者；
2. **消费方依赖过宽能力（ISP 违背）**：即便方法只有一两个参数，但传入的是包含增删改查、事务、关闭的胖接口或整个页面控制器，而函数仅读取其中一项能力，导致无关能力变动迫使所有消费方与实现同步修改；
3. **违背单一职责导致方法不纯净与参数膨胀**：一个辅助函数同时混杂不同变化原因的职责（如通用并发调度直接操心业务请求、工具解析、结果槽位或业务错误分类；纯分类函数顺带写结构化日志），被迫接入大量“搬运参数”，或把仅在子阶段内部生效的局部取消上下文、临时错误切片外泄到外层再传回。若仅用一层临时“大杂烩”结构体把参数打包藏起，只是把显式耦合变成隐式耦合，职责依然混杂。

## 适用边界

这里只判断接口能力范围、函数参数最小化、方法职责内聚与文件划分。返回契约过宽、错误归属与按生命周期分层持有依赖归[上游契约](../architecture/upstream-contract-narrowing.md)，替换实现后的行为兼容归[行为可替换性](../logic/behavioral-substitution.md)，函数内防御分支归[内部防御](../architecture/internal-over-validation.md)，整包字段解包与对象所有权穿透归[字段归属](./explicit-field-ownership.md)，线性循环内的回调控制反转归[控制流](./control-flow.md)，取消信号检查点归属归[取消边界](../logic/cancellation-boundaries.md)。

**[EXCEPTION]**
- 导出 API、接口实现、框架回调、生成绑定、反射注册或平台专用代码可能没有直接引用。核实支持的构建目标与外部契约；不能排除间接消费时列为待核实。
- 天然内聚的领域值对象（如单个工具的执行环境 `Environment`、请求参数快照）可直接按值复用，不因当前函数只读其中两三个字段就机械拆碎；重点拦截的是胖能力接口、胖控制器以及为隐藏职责混杂而新造的“搬运参数袋”。
- 单一职责不等于“所有函数都必须是数学纯函数”：计算与分类函数尽量保持纯净；编排函数按序串联多个必要步骤，以及调度/资源管理函数承担本职责必需的并发、取消或关闭副作用，均不违背本规则。

## 审查要点

- **清理无用预留与空壳**：对变更涉及的符号查真实消费者和签名约束，仅在已确认调用范围闭合时清理无用导出、固定值占位参数、未读即覆盖初始化或纯转发空壳；有适配、隔离或生命周期职责的薄层不算空壳。
- **消费方能力最小化（ISP）**：核对参数暴露的方法、字段与回调是否远超消费需求。Go 优先消费方最小接口或直接传函数；TS 优先精准 Props 或结构化子类型，不把整套控制器/全功能 Store 塞给只读展示或单一动作节点。
- **按单一职责拆纯方法并核对间接依赖**：辅助函数参数列表膨胀时，检查是否混杂了调度、业务读写、日志或错误策略。把可独立的调度原语、纯计算/纯分类拆纯，且不仅看签名参数，还核查内部调用链是否仍隐式依赖具体业务错误码或全局状态；严禁靠新建“全量上下文打包结构体”把耦合藏到接收者里。
- **局部状态收回所属子过程**：仅在子阶段内部生效的局部派生取消上下文、临时错误收集容器或并发原语，应收回该子过程内部创建并由返回值交出结果，严禁提前在外层分配再层层透传。
- **按内聚与变化频率划分文件**：避免为单一错误常量、简短别名或零星辅助函数制造碎片化微型文件（如微型 `errors`、`types`、`helpers` 文件）。

## 正反例对照

### 例 1：清除零调用方预留导出、固定值占位参数、空壳转发与冗余初始化

**[BAD] 保留零调用方函数、空壳包装、永远传 `false` 的占位参数与未读即覆写的默认值**

```go
// 零调用方的“预留”导出函数 + 仅做一层转发的空壳包装
func FormatAuditHint(id string) string { return id }
func LoadItemWrapper(ctx context.Context, id string) (Item, error) { return loadItem(ctx, id, false) }

// strict 全仓永远传 false；item 先构造默认值未读取即被直接覆盖
func loadItem(ctx context.Context, id string, strict bool) (Item, error) {
	item := defaultEmptyItem()
	loaded, err := repo.Get(ctx, id)
	if err != nil {
		return Item{}, err
	}
	item = loaded
	return item, nil
}
```

**[GOOD] 仅保留真实消费的最小签名，随改随清死代码与多余中间初始化**

```go
func LoadItem(ctx context.Context, id string) (Item, error) {
	return repo.Get(ctx, id)
}
```

### 例 2：按单一职责拆纯并发调度并收回局部状态，不以打包结构体或间接依赖掩盖耦合

前提：单次批处理中需对一段独立只读任务做有界并发调度，任一任务报致命错误时取消同段其余任务，等待全部协程退出后由调用方按业务策略汇总错误。

**[BAD] 并发调度函数混入业务上下文与结果槽位，局部取消和错误切片也外泄到外层（或把这些全塞进临时 `batch` 结构体隐藏耦合）**

```go
// 职责混杂：并发调度器被迫感知 req、outputDir、results、completed 与外层 batchCtx
func (s *Service) runParallelSegment(
	outerCtx context.Context,
	batchCtx context.Context,
	cancelBatch context.CancelFunc,
	req BatchRequest,
	outputDir string,
	start int,
	end int,
	results []ItemResult,
	completed []bool,
	segErrs []error,
) {
	// ... 既控并发信号量，又直接取 req.Items[idx] 执行业务并写 results/completed
}
```

**[GOOD] 拆纯为只负责有界并发调度与出错早停的原语，局部状态留在内部，业务错误优先级汇总留在调用方**

```go
// 单一职责：仅负责 [0, count) 的有界并发调度与出错早停，零业务类型与业务错误码依赖。
func runConcurrent(
	ctx context.Context,
	count int,
	maxConcurrency int,
	run func(runCtx context.Context, offset int) error,
) ([]error, int) {
	segCtx, cancelSeg := context.WithCancel(ctx)
	defer cancelSeg()

	segErrs := make([]error, count)
	sem := make(chan struct{}, min(count, maxConcurrency))
	var wg sync.WaitGroup
	dispatched := 0

dispatch:
	for offset := range count {
		if segCtx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-segCtx.Done():
			break dispatch
		}
		if segCtx.Err() != nil {
			<-sem
			break
		}
		dispatched++
		wg.Go(func() {
			defer func() { <-sem }()
			if err := run(segCtx, offset); err != nil {
				segErrs[offset] = err
				cancelSeg()
			}
		})
	}
	wg.Wait()
	return segErrs, dispatched
}
```

### 例 3：按消费方最小能力收窄依赖（ISP），拒绝单参数胖接口与胖控制器

**[BAD] 只读标题却依赖全功能胖 `Store`；只展示名称的组件却接整套工作区控制器**

```go
type Store interface {
	GetTitle(ctx context.Context, id string) (string, error)
	Save(ctx context.Context, item Item) error
	Delete(ctx context.Context, id string) error
	Close() error
}

func RenderHeader(ctx context.Context, store Store, id string) (string, error) {
	return store.GetTitle(ctx, id)
}
```

**[GOOD] 按消费方真实需要声明最小函数或窄接口，隔离无关能力变动**

```go
func RenderHeader(
	ctx context.Context,
	loadTitle func(ctx context.Context, id string) (string, error),
	id string,
) (string, error) {
	return loadTitle(ctx, id)
}
```
