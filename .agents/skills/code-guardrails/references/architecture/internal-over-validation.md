---
stage: architecture
scope: universal
triggers:
  - 内部代码对前序产物、策略、枚举或统计值进行判空、判零、Valid、normalize 或静默回退
  - 已构造的内部错误反复过滤参数，或发布只读对象时重复复制集合
rule: 只有证明同一保证覆盖所有相关入口且到使用点一直有效，才能判定内部防御冗余。
---

# 内部防御是否仍有必要

## 根本错因

把已有保证的数据当作新外部输入，或反过来仅凭「内部对象」就相信它不会变。真正要核实的是保证能否一直成立到消费点。

## 适用边界

只判断一处已有或拟新增的内部检查、回退、过滤或拷贝是否必要。谁应建立原始保证见[校验归属](./validation-boundaries.md)，若分支由上游返回契约过宽（通用 `error`、双通道失败或允许传出 `nil`）逼出先看[上游契约](./upstream-contract-narrowing.md)，对外错误映射见[错误契约](../logic/error-protocol.md)。

## 审查要点

1. **说清保护对象**：把 `<= 0`、`== ""`、`!= ""`、`== nil`、`!Valid()`、`normalize*` 还原成一句业务判断。正常分支、存在性查询、可选值与防御性修补不能只凭语法归为一类。
2. **找出保证与反例**：查生产代码、所有相关构造路径及调用方，确认同一字段、同一限制、同一版本。特别核对恢复入口、运行时覆盖、回调、别名写入及计算后的新值。
3. **判断删除的可观察影响**：若前序保证完备且中途未失效，去掉重复自检和静默重算，不给死分支换错误码。如果是上游漏建保证，先修源头。只查到部分入口时，不推断其余路径也成立。

## 正反例对照

### 例 1：配置保证与动态剩余额度

前提：所有调用均使用已校验的模型配置，`ContextWindow > MaxOutput > 0`，提供方标识非空；前序检查产出的 `estimatedTokens` 为正，策略为内部常量，期间没有覆盖。

**[BAD]** 在消费点重复检查配置，重新清洗内部策略，并静默改用另一套统计口径。

```go
if model.ContextWindow <= 0 || model.MaxOutput <= 0 || model.ProviderID == "" {
	return Result{}, ErrContract
}
policy = normalizePolicy(policy)
if estimatedTokens <= 0 {
	estimatedTokens = recomputeTokens(req)
}
```

**[GOOD]** 直接使用已有保证的输入。但扣减安全余量后产生的是新值，原来的大小关系不能证明仍有可用空间。

```go
available := model.ContextWindow - model.MaxOutput - policy.Margin(model.ContextWindow)
if available <= 0 {
	return Result{}, ErrResourceLimit
}
return compressWithinBudget(req, estimatedTokens, available)
```

**[EXCEPTION]** 扩展钩子可能换掉模型，或有效上限可能随请求缩小。此时应核对变更点是否重建了相关保证，而不是在所有下游删除检查。

### 例 2：只读集合与可变引用

**[BAD]** 已证实构造完成后转移所有权、没有写入者，仍在每个内部包装层复制同一集合。

```go
return &Catalog{groups: slices.Clone(groups)}
```

**[GOOD]** 同一只读生命周期内复用已发布数据。

```go
return &Catalog{groups: groups}
```

**[EXCEPTION]** 调用方会复用底层数组，或消费者需要独立可变快照时，优先改变所有权，否则在分界处复制必要部分。`slices.Clone` 只复制元素，不能自动隔离元素内部引用。

### 例 3：内部构造值与对外、恢复边界

**[BAD]** 对仅由内部常量产生的展示枚举和已保证的统计值反复调用 `Validate()`；在构造、读取内部错误时反复按全码表过滤参数，误删新字段，却未验证允许键中的值是否可公开。

**[GOOD]** 已确认来源和只读生命周期时，内部直接保存结构化错误。对外输出仍按契约选择安全参数；从文件恢复的判别字段、必填载荷和实际驱动状态转移的枚举仍须由恢复入口验证。内部构造与外部恢复不能仅因共用类型就假定具有相同保证。
