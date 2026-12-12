---
archived: true
archived_to: [code-guardrails]
---

# 共享核心模型保持行为纯净：单层协议与适配规则不挂在共用数据结构上

## 核心思考方式 / 根因

分层架构中，最底层的共享模型包（如 `core`）被所有上层单向依赖，因此极容易变成“顺手挂方法”的垃圾桶。只要某个判断逻辑碰巧只用到了 `core.ModelConfig` 和 `core.ReasoningState` 里的几个字段，开发者就很容易顺手写成 `ModelConfig.CanReplayReasoningState(state)`。

这种做法表面上看“面向对象很顺手”，实际上破坏了模块边界：推理状态能否原样重放，是一条**纯粹的协议编码层规则**，全仓只有协议编码器关心，领域模型、存储层、配置层和前端都不消费它。把单层规则挂在共享配置结构体上，会导致共享模型承担不属于自己的协议决策职责；若调用方再把该结构参数起名为 `config`，更会造成“协议层反向依赖配置策略”的错觉。

**第一性问题**：一个方法是所有消费该数据结构的层都需要依赖的**通用领域不变量**，还是只服务于某一个特定层次（如协议适配、存储编解码、界面渲染）的**局部策略规则**？

## 落地拆分 / 判断标准

1. **共享模型只留数据与跨层共性方法**：`core` 层的结构体只保留纯字段、基础构造/定位辅助（如 `Choice()`、`Reported()`）以及跨层边界门禁校验；绝不承载单个子系统专属的策略逻辑。
2. **按真实调用方归属决定方法落点**：如果一个方法全仓只有协议层（或存储层、调度层）调用，就应当写成该层内部的包函数（如 `provider.CanReplayReasoningState(target, state)`），而不是挂到 `core` 的共享类型上。
3. **不因“只用到 A 和 B 两个字段”就把方法挂在 A 上**：决定方法归属的是**领域语义与变化原因**，不是参数类型清单。当协议重放规则未来演化（例如某协议放宽跨小版本重放或增加额外协议字段判断）时，改动应当被严格限制在协议层内部，绝不波及共享模型层。

## 常见反模式

- **协议规则挂在共享配置结构上**：把 `CanReplayReasoningState` 写成 `core.ModelConfig` 的方法，全仓仅 `anthropic` 与 `openai_responses` 编码器调用，导致共享模型混入上游协议重放语义。
- **存储或传输规则渗入领域实体**：在共享领域实体上挂 `SQLiteColumns()`、`SSEEventName()` 或 `DisplayBadgeColor()` 等仅服务于单一外围层的行为方法。

## 正反案例对照

### 案例 1：将协议重放判定从共享模型配置移回协议层

**[BAD] 仅由协议编码器消费的重放规则挂在共享 `ModelConfig` 上，污染共享模型并制造层边界混淆**

```go
// core/model.go（共享纯数据模型层）
type ModelConfig struct {
	ProviderID string
	ModelID    string
	APIFormat  ProviderProtocol
}

// 协议重放规则混入共享模型，配置/存储/门面层完全不需要此方法
func (c ModelConfig) CanReplayReasoningState(state *ReasoningState) bool {
	return state != nil &&
		state.ProviderID == c.ProviderID &&
		state.Protocol == c.APIFormat &&
		state.ModelID == c.ModelID
}

// internal/provider/anthropic/encoder.go
if !config.CanReplayReasoningState(state) {
	return encodedBlock{}, false, nil
}
```

**[GOOD] 共享模型保持纯数据结构，协议重放规则内聚在 `provider` 包内**

```go
// core/model.go（仅承载跨层共享纯数据）
type ModelConfig struct {
	ProviderID string
	ModelID    string
	APIFormat  ProviderProtocol
}

// internal/provider/provider.go（协议层自有规则，供各协议编码器复用）
func CanReplayReasoningState(target core.ModelConfig, state *core.ReasoningState) bool {
	return state != nil &&
		state.ProviderID == target.ProviderID &&
		state.Protocol == target.APIFormat &&
		state.ModelID == target.ModelID
}

// internal/provider/anthropic/encoder.go
if !provider.CanReplayReasoningState(target, state) {
	return encodedBlock{}, false, nil
}
```
