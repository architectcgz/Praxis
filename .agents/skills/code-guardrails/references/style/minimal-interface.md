---
stage: style
scope: universal
triggers:
  - 增删导出符号、方法参数、初始化步骤或拆分包与文件粒度
  - 存在零调用方预留导出、纯转发空壳、固定值占位参数、未读即覆盖或碎片化微型文件
rule: 只清理已证实无消费者、无契约职责的符号和占位参数，按职责与变化频率组织文件。
---

# 接口最小化、包内聚与清死代码

## 根本错因

出于“以后可能会用到”或追求形式对称，在代码中保留零调用方导出符号、仅做转发/别名的空壳层、调用方永远传固定值的占位参数、未读取即被覆盖的冗余初始化，以及把几十行以内的错误常量/零星工具拆成大量微型文件，会持续制造维护噪音并误导后续开发者以为存在隐藏调用契约。

## 适用边界

这里只判断接口、参数或包装是否有消费职责。函数内部的防御分支归[内部防御](../architecture/internal-over-validation.md)。

**[EXCEPTION]** 导出 API、接口实现、框架回调、生成绑定、反射注册或平台专用代码可能没有直接引用。核实支持的构建目标与外部契约；不能排除间接消费时列为待核实。

## 审查要点

- 对变更涉及的符号查真实消费者和签名约束，仅在已确认调用范围闭合时清理无用预留、标签或转发；有适配、隔离或生命周期职责的薄层不算空壳。
- 核对方法签名是否存在调用方永远传固定值而内部从不读取的占位参数。
- 核对相邻步骤是否存在先构造默认/空对象、未读取即被覆盖丢弃的冗余初始化。
- 以职责内聚与变化频率作为拆文件标准，避免为单一错误常量、简短别名或零星辅助函数制造碎片化微型文件（如微型 `errors`、`types`、`helpers` 文件）。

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
