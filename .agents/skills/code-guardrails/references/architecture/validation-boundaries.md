---
stage: architecture
scope: universal
triggers:
  - 设计外部入参、配置、落盘数据、第三方响应或系统副作用的校验入口
  - 同一约束由多个模块分别定义，或同一字段有多个来源且覆盖顺序不明
  - 底层执行器承担上层业务校验，或上层代替协议层处理私有限制
rule: 由能建立该保证的边界负责校验；明确权威来源及合法覆盖点，不把私有约束推给其他模块。
---

# 校验归属与权威来源

## 根本错因

没有明确谁接收不可信数据、谁知道约束、谁能改变结果。于是同一条规则分散在多个模块，底层重试器开始解释业务内容，或配置中的联动条件被单次覆盖破坏。

## 适用边界

这里只回答「谁负责建立保证」。已建立保证后是否还要复检或回退，见[内部防御](./internal-over-validation.md)；如何保留已解析的类型信息，见[类型解析](./type-boundary-parsing.md)；检查顺序见[失败顺序](../logic/fail-fast-by-cost.md)。

## 审查要点

- 按具体约束追踪「外部来源 → 首个能解释它的入口 → 允许修改它的步骤 → 消费方」。一个输入可有多个不同的约束，不能只按字段名合并。
- API、RPC、CLI 与配置入口承担格式、范围和规范化；持久化恢复入口检查版本、必填载荷及恢复所依赖的跨字段关系。不要让无业务语义的共享原语选择业务错误码。
- 协议适配层检查第三方响应状态、内容类型、帧结构和协议限制；模型生成的工具参数、结构化结论等由知道目标格式的消费边界解释。传输层不据此自行决定业务重试。
- 文件路径的词法约束与实际打开时的资源安全是两种保证。前者不能替代紧贴操作的安全打开、路径限制和句柄类型核验；单独先查路径再打开不能排除中途被替换。
- 配置与请求出现同名字段时，先查是否有独立业务语义、覆盖权限与优先级。如确需覆盖，合并点负责形成完整有效值并建立受影响的联动保证。

## 正反例对照

### 例 1：传输重试与业务输出校验

**[BAD]** 在纯传输重试器中注入业务解析回调，使无效业务内容被错误归为网络故障并自动重试。

```go
var assessment RiskAssessment
_, err := caller.Do(ctx, Call{
	Request: req,
	Validate: func(r Response) error {
		parsed, err := parseRiskAssessment(r.Text, maxBytes)
		assessment = parsed
		return err
	},
})
```

**[GOOD]** 传输层只重试契约允许重试的传输故障。上层判断输出是否完整，再按业务格式解析；是否重新生成由业务契约决定。

```go
resp, err := retryTransport(ctx, retryPolicy, func(attemptCtx context.Context) (Response, error) {
	return client.Complete(attemptCtx, req)
})
if err != nil {
	return RiskReview{}, err
}
if resp.StopReason != StopCompleted && resp.StopReason != StopSequence {
	return RiskReview{}, ErrUnexpectedStop
}
assessment, err := parseRiskAssessment(resp.Text, maxBytes)
if err != nil {
	return RiskReview{}, NewContractError(err)
}
return RiskReview{Assessment: assessment}, nil
```

### 例 2：装配配置与实际打开文件

**[BAD]** 日志组件重写调用方的配置路径，遇到非法上限又静默用默认值，导致实际打开位置和轮转策略偏离已确认的配置。

```go
path = strings.TrimSpace(path)
if opts.MaxFileBytes <= 0 {
	opts.MaxFileBytes = defaultMaxFileBytes
}
return openRotatingSink(filepath.Clean(path), opts)
```

**[GOOD]** 当装配入口已按产品契约规范化路径并确定轮转上限，日志组件直接使用配置。实际文件仍可能在装配后被替换，打开时通过目标平台支持的安全原语限制链接并核验实际句柄，不能靠再次裁剪字符串保证安全。

### 例 3：配置与请求重复提供输出上限

**[BAD]** 模型配置已保证 `0 < MaxOutputTokens < ContextWindow` 且 `Thinking.BudgetTokens < MaxOutputTokens`。请求再附带一个更小的同名值，预算层和协议层各取一个，编码器被迫私自禁用思考或放大上限。

```go
type Request struct {
	Model           ModelConfig
	MaxOutputTokens int
	Messages        []Message
}
```

**[GOOD]** 若需求只有一个硬上限，预算与编码都消费 `req.Model.MaxOutputTokens`，请求不重复声明。摘要篇幅等独立的内容要求由生成与验收环节负责，不把提示词当作硬上限。

**[EXCEPTION]** 若单次请求确实允许收紧硬上限，不能直接删字段。明确缺省与显式覆盖的区别，在请求构造处合并并检查受影响的窗口和思考预算，消费方只读合并结果。
