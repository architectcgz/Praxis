---
stage: architecture
scope: 采用共享模型层且多个消费者需要同一语义的数据
triggers:
  - 跨层聚合返回体或共享结构体使消费方反向依赖实现包
  - 在共享模型上挂载业务/协议/编解码方法，或把实现私有字段塞进核心模型
rule: 共享模型层只承载稳定跨层数据结构与纯数据判断，保持零反向依赖、零私有泄露与零空壳平行 DTO。
---

# 共享核心模型归属与行为纯净度

## 根本错因

共享模型层的职责边界在两个相反方向上极易失守：
1. **跨层纯数据滞留底层实现包**：按“哪个底层模块最先构造它”把跨层汇总结果留在内部实现包，并顺手夹带内部错误指针或实现态字段，导致上层依赖倒灌、逼出重复维护的平行 DTO 并模糊脱敏边界；
2. **单层规则污染共享模型**：因为某个策略判断“碰巧只用到共享结构的几个字段”，就顺手把仅单一外围层（协议编码、存储映射、界面渲染）关心的行为挂在共享数据结构上，破坏单向依赖与单一变化原因。

## 适用边界

本条判断类型与私有行为的归属，不要求为单个消费者新建共享层。语义、版本或公开字段确有差异时，边界模型可以独立；消费端绕过生成类型另抄同一份契约归[跨端契约](./ipc-contract-boundary.md)。

## 审查要点

- **按最外层消费者定数据归属（最小公共底层）**：会被业务门面、适配层或外部接口直接消费的纯数据结构（含集合汇总、分页结果、单项损坏隔离清单）必须定义在各消费方单向依赖的共享模型层，禁止留在底层内部实现包或在边界重复定义平行 DTO。
- **区分对外纯数据与包内运行态**：仅带连接句柄、锁、缓存指针或包内流转的中间上下文留在实现包；进入共享层的跨层值对象必须保持纯净脱敏（仅携带对外脱敏的结构化失败值，不夹带原始异常链或堆栈）。
- **按真实调用方归属定方法落点**：共享模型只留纯字段、跨层共性辅助与边界门禁校验；全仓仅单一外围层调用的规则（如协议重放判定、数据库列映射、事件名格式）必须内聚在对应外围层，严禁挂在共享类型上。

## 正反例对照

### 例 1：跨层汇总结构与脱敏失败值上移共享模型层，消灭平行 DTO

**[BAD] 跨层返回结构留在底层存储实现包且夹带内部错误对象，外层被迫复制平行 DTO**

```go
// storage/catalog/store.go（内部实现层）
type InvalidItem struct {
	ID    string
	Path  string
	Error *InternalError // 夹带内部诊断链，无法直接安全出站
}
type ItemList struct {
	Items   []model.Item
	Invalid []InvalidItem
}

// adapter/catalog.go（不能依赖内部实现，被迫重抄平行 DTO 并写样板拷贝）
type InvalidItemDTO struct { ID, Path string; Error model.Failure }
type ItemListDTO struct { Items []model.Item; Invalid []InvalidItemDTO }
```

**[GOOD] 跨层纯值对象与脱敏 `Failure` 定义在共享模型层，实现层与外层零拷贝共用**

```go
// model/item.go（零内部依赖的共享模型层）
type InvalidItem struct {
	ID    string  `json:"id"`
	Path  string  `json:"path"`
	Error Failure `json:"error"` // 仅携带脱敏后的稳定错误码与白名单参数
}
type ItemList struct {
	Items   []Item        `json:"items"`
	Invalid []InvalidItem `json:"invalid"`
}

// storage/catalog 与 adapter 直接共用 model.ItemList，零平行 DTO 与拷贝
```

### 例 2：单层协议/适配规则内聚在消费层，不挂在共享模型上

**[BAD] 仅协议编码器消费的重放判定规则挂在共享 `ModelConfig` 上**

```go
// model/config.go
func (c ModelConfig) CanReplayReasoningState(s *ReasoningState) bool {
	return s != nil && s.ProviderID == c.ProviderID && s.Protocol == c.Protocol && s.ModelID == c.ModelID
}
```

**[GOOD] 共享模型保持纯数据结构，协议规则内聚在协议层包函数中**

```go
// protocol/replay.go
func CanReplayReasoningState(target model.ModelConfig, s *model.ReasoningState) bool {
	return s != nil && s.ProviderID == target.ProviderID && s.Protocol == target.Protocol && s.ModelID == target.ModelID
}
```
