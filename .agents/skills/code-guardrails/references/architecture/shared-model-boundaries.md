---
stage: architecture
scope: 分层架构中的跨层数据结构与模块依赖方向
triggers:
  - 跨层聚合返回体滞留实现包，或在共享模型上挂载单层私有方法/字段
  - 高层业务直接构造具体数据库/网络客户端、按第三方 SDK 私有错误写业务分支，或通用层反向依赖页面/宿主实现
rule: 共享模型只承载跨层纯数据与共性判断；高层业务依赖稳定边界而非外围实现细节，且不为假想扩展预造镜像接口。
---

# 共享核心模型归属、依赖方向与行为纯净度

## 根本错因

跨层模型与依赖边界在三个方向上极易失守：
1. **跨层纯数据滞留底层实现包**：按“哪个底层模块最先构造它”把跨层汇总结果留在内部实现包，并顺手夹带内部错误指针或实现态字段，导致上层依赖倒灌、逼出重复维护的平行 DTO 并模糊脱敏边界；
2. **单层规则污染共享模型**：因为某个策略判断“碰巧只用到共享结构的几个字段”，就顺手把仅单一外围层（协议编码、存储映射、界面渲染）关心的行为挂在共享数据结构上，破坏单向依赖与单一变化原因；
3. **高层业务与通用层依赖方向倒置（DIP 失守）**：核心业务直接实例化具体数据库/传输实现或按某第三方 SDK 私有错误/状态写核心分支，或通用 Hook/基础组件反向引入具体页面 Store 与宿主实现（甚至为了绕开循环依赖再加一层纯转发），导致外围实现替换时被迫修改本应稳定的核心业务。

## 适用边界

本条判断跨层数据类型、单层私有行为归属及高层到低层的依赖方向，不要求为单个消费者新建共享层。语义、版本或公开字段确有差异时，边界模型可以独立；消费端绕过生成类型另抄同一份契约归[跨端契约](./ipc-contract-boundary.md)，消费方接口能力是否过宽归[最小接口](../style/minimal-interface.md)，替换实现后的行为兼容归[行为可替换性](../logic/behavioral-substitution.md)。

**[EXCEPTION]**
- **禁止教条化 DIP**：只在存在**真实多实现、必须反转跨层依赖方向、或需要隔离外部 I/O 副作用**时才抽接口；普通业务函数直接调用稳定的具体实现完全合法，严禁给每个具体结构体自动配一份 1:1 镜像接口。
- **禁止教条化 OCP**：对内部封闭枚举新增合法 `switch` 分支属于正常演化，不必为此强造插件注册表；只有当新增真实外部协议或渠道被迫改遍多个无关核心模块时，才需收口协议边界。

## 审查要点

- **按最外层消费者定数据归属（最小公共底层）**：会被业务门面、适配层或外部接口直接消费的纯数据结构（含集合汇总、分页结果、单项损坏隔离清单）必须定义在各消费方单向依赖的共享模型层，禁止留在底层内部实现包或在边界重复定义平行 DTO。
- **区分对外纯数据与包内运行态**：仅带连接句柄、锁、缓存指针或包内流转的中间上下文留在实现包；进入共享层的跨层值对象必须保持纯净脱敏（仅携带对外脱敏的结构化失败值，不夹带原始异常链或堆栈）。
- **按真实调用方归属定方法落点**：共享模型只留纯字段、跨层共性辅助与边界门禁校验；全仓仅单一外围层调用的规则（如协议重放判定、数据库列映射、事件名格式）必须内聚在对应外围层，严禁挂在共享类型上。
- **核对高层与通用层的行为依赖方向（DIP）**：检查核心业务是否直接构造具体存储/HTTP 客户端、是否依赖具体协议或第三方 SDK 的私有异常决定业务策略，检查通用 Hook/基础模块是否反向引用页面 Store 或宿主实现；遇循环依赖时必须纠正职责与依赖方向，严禁加纯转发壳掩盖环。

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

### 例 3：高层核心依赖最小稳定边界而非具体外围实现与 SDK 私有错误（DIP）

前提：核心循环既服务主代理（带审批门控）也服务子代理（无审批），且核心编排不关心底层协议或具体审批实现细节。

**[BAD] 核心循环直接依赖具体审批实现包与底层 HTTP 客户端状态码**

```go
// core/run/loop.go
func (l *Loop) step(ctx context.Context, gate *approval.RunGate) error {
	// 核心业务直接按上游某 SDK 私有错误做分支，更换底层实现即被迫改核心逻辑
	if err := gate.Authorize(...); errors.Is(err, sqlite.ErrBusy) {
		return retryLater()
	}
	return nil
}
```

**[GOOD] 消费方边界定义最小接口，底层私有错误在实现边界归一为领域稳定错误码**

```go
// core/run/toolexecution/executor.go（在需要反转依赖的边界定义最小接口）
type Authorizer interface {
	Authorize(ctx context.Context, req approval.Request) (approval.Result, error)
}

// 底层存储/传输实现在边界归一为 core.ErrExecutionStorageError 等领域稳定错误，
// 核心编排只按领域稳定错误码分支，不感知 sqlite/SDK 私有细节。
```
