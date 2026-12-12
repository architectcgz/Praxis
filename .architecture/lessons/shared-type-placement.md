---
archived: true
archived_to: [code-guardrails, code-style]
---

# 跨层数据结构归属：按消费边界落位共享层，不按实现包就近定义

## 核心思考方式 / 根因

数据结构放在哪一层，不该由“哪个模块最先构造它”决定，而应由**它要穿透到哪一层被消费**决定。

在分层架构里，很容易出现一种惯性：某个存储或底层实现扫描数据后需要返回一个组合结果（例如“正常条目列表 + 单项损坏隔离清单”），开发者就顺手把结果结构体定义在该实现包（尤其是 `internal/` 下）里。问题在于，只要这个结果最终要一路透传到业务门面、外部宿主甚至前端展示，它本质上就是**跨层共享契约**，而不是底层实现的私有结构。

把跨层契约塞进底层内部实现包，会直接引发三个连锁问题：
1. **依赖倒灌**：上层业务与门面被迫依赖底层实现包的具体类型，无法只面向抽象或公共模型工作。
2. **逼出平行 DTO**：禁止直接引用 `internal/` 的宿主适配层或外部调用方拿不到原类型，只能再抄一套几乎一模一样的结构体并编写样板拷贝代码，后续增删字段极易漂移。
3. **边界失守**：留在内部包里的结构体很容易顺手夹带内部态字段（如带原始堆栈和系统错误链的内部错误指针），一旦需要序列化出站，就会出现脱敏边界不清或被迫二次转换的问题。

## 落地拆分 / 判断标准

判断一个结构体应该放在**共享模型层**还是留在**具体实现包**，按以下四条顺序核对：

1. **按最外层消费者定归属（最小公共底层）**：如果一个纯数据结构会被门面、宿主适配层或外部接口直接作为入参或返回值消费，它就应该定义在所有层都能单向依赖的共享模型层（如 `core`），而不是定义在某个 `internal/` 实现包中。
2. **区分“对外纯数据”与“包内运行态”**：只有带连接句柄、锁、缓存指针或仅在本包内部流转的中间结果（例如文件句柄包装、扫描游标上下文）才留在实现包；跨层只读值对象与列表汇总结构应上移至共享层。
3. **共享层结构必须保持纯净脱敏**：进入共享层的跨层值对象只能引用同层的纯值类型（例如对外脱敏的结构化失败值 `Failure`，而非带原始 `Cause` 链的内部 `*Error`），从类型层面阻断内部实现细节泄露。
4. **消费方零拷贝直传**：当共享模型层定义好跨层值对象后，底层存储、中间业务与最外层宿主直接共用同一类型，接口契约与序列化标签只需维护一份。

## 常见反模式

- **按“生产者就近”定义跨层返回值**：因为存储层最先组装出 `CatalogResult` 或 `InvalidItem`，就把它留在 `internal/storage`，导致上层门面和传输层被迫重复声明同构 DTO。
- **跨层返回体混入内部诊断错误**：在扫描结果项里直接放带原始底层错误链的 `*InternalError`，序列化出站时要么泄露内部细节，要么又得额外造一层转换结构剥离字段。
- **只把单条实体放共享层，把集合/异常项留在底层**：单个实体 `Item` 在共享层，但 `ItemList`、`InvalidItem` 却留在存储实现包，导致跨层调用一半用共享模型、一半耦合底层实现包。

## 正反案例对照

### 案例 1：跨层列表与单项损坏清单的归属

**[BAD] 将跨层返回结构体留在内部存储实现包，并夹带内部错误指针，迫使上层复制平行 DTO**

```go
// internal/storage/catalog/store.go（内部实现包）
package catalog

type InvalidItem struct {
    ID    string
    Path  string
    Error *core.Error // 夹带内部诊断 Cause，无法直接安全出站
}

type ItemList struct {
    Items   []core.Item
    Invalid []InvalidItem
}

type Store interface {
    List(ctx context.Context, limit int) (ItemList, error)
}

// adapter/bindings/catalog.go（严禁依赖 internal 包，被迫重抄平行 DTO 并逐字段转换）
type InvalidItemDTO struct {
    ID    string       `json:"id"`
    Path  string       `json:"path"`
    Error core.Failure `json:"error"`
}

type ItemListDTO struct {
    Items   []core.Item      `json:"items"`
    Invalid []InvalidItemDTO `json:"invalid"`
}
```

**[GOOD] 将纯跨层返回结构与脱敏失败值收敛到共享模型层，实现包与外部宿主零拷贝共用**

```go
// core/item.go（零内部依赖的共享模型层）
package core

type InvalidItem struct {
    ID    string  `json:"id"`
    Path  string  `json:"path"`
    Error Failure `json:"error"` // 仅携带脱敏后的稳定错误码与白名单参数
}

type ItemList struct {
    Items   []Item        `json:"items"`
    Invalid []InvalidItem `json:"invalid"`
}

// internal/storage/catalog/store.go（实现包仅消费并产出共享模型）
package catalog

type Store interface {
    List(ctx context.Context, limit int) (core.ItemList, error)
}

// adapter/bindings/catalog.go（直接透传 core.ItemList，无需重复 DTO 与拷贝）
func (b *CatalogBindings) ListItems(ctx context.Context, limit int) (core.ItemList, error) {
    return b.app.ListItems(ctx, limit)
}
```
