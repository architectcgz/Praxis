---
stage: logic
scope: universal
triggers:
  - 编写包含多步校验、磁盘 I/O、加锁、外部/模型调用、资源分配或人工确认的链路
  - 纯内存可判定的格式、权限、范围、去重或词法边界检查被推迟到重操作之后
rule: 保持权限、错误优先级与状态一致性的前提下，把必然失败的廉价检查放到昂贵操作之前。
---

# 按代价由轻到重早返回

## 根本错因

任何处理链路都由不同代价的步骤组成：纯内存判断（微秒级） -> 本地状态或元数据查询（毫秒级） -> 加锁、磁盘大读写、网络 RPC、外部服务/模型调用、资源分配与人工交互（百毫秒到分钟级，且常伴随配额消耗、锁竞争或不可逆副作用）。

当代码未按“代价由轻到重”安排校验与操作顺序时，会出现两类典型逻辑缺陷：
1. **先干重活再判轻条件**：明明靠纯内存就能立刻判否的输入（非法格式、权限不符、范围越界、词法边界违背、批量目标重复），却被拖到外部调用、加锁、落盘或人工确认之后才报错，导致必败请求白白消耗高代价资源与用户注意力；
2. **借口“后面还要实检”放弃前置拦截**：因为最终副作用前还需要做一次依赖实时状态的核验（如并发版本核对或真实文件系统链接解析），就把原本纯内存即可确定的拒绝条件一并推到链路末尾。

## 适用边界

只判断已确认必要且归属正确的步骤能否安全调序。检查本身是否重复见[内部防御](../architecture/internal-over-validation.md)；顺序不变、只是缩短嵌套见[控制流](../style/control-flow.md)。

**[EXCEPTION]** 若提前检查会在鉴权前暴露资源是否存在、改变约定错误优先级或读取未受保护的状态，就不能按成本重排。以下顺序只用于依赖和契约允许互换的步骤。

## 审查要点

对改动中每条包含多步操作或外部/磁盘/锁/交互调用的链路，逐段反问：**在进入下一个更重的操作之前，所有凭当前信息就能低成本确定不合适的条件，是否都已经早返回了？**

- **按代价分层拦截**：
  1. 纯内存确定性校验（非空、范围、语法解析、词法边界、目标去重、静态角色与权限）必须排在最前；
  2. 轻量本地元数据检查次之；
  3. 重操作（大块磁盘 I/O、临时文件落盘、加锁/事务、网络 RPC、外部审核/模型调用、人工确认与真实副作用）必须排在所有廉价确定性检查之后。
- **补齐前置所需的最小只读上下文**：若前置准备阶段因拿不到只读约束（如允许目录范围、配额上限、调用方权限）而被迫把廉价检查推迟到重操作阶段，应通过只读参数显式透传该约束，而不是放弃早返回。
- **不以流式/全量读取代前置拦截**：处理上传、导入、大流或大响应时，先拦静态权限与格式，再按上限流式限长读取，超限立即中止，不在全量落盘后才检查体积上限。
- **前置快速失败与副作用前实时复核各司其职**：外部易变状态（并发版本、磁盘符号链接等）仍需紧贴副作用前做最小实时复核；但静态确定性失败必须在重操作前拦死，两者正交、互不替代。

## 正反例对照

### 例 1：外部审核与加锁前先完成纯内存解析与边界早返回

**[BAD] 先触发外部审核并获取锁，最后才做纯内存语法与边界校验，必败请求空耗外部调用与锁竞争**

```go
func applySpec(ctx context.Context, workspaceRoot, rawSpec string) error {
	// 重操作 1：外部审核或人工确认
	if err := reviewClient.Approve(ctx, rawSpec); err != nil {
		return err
	}
	// 重操作 2：获取工作区互斥锁
	unlock := workspaceLock.Acquire(workspaceRoot)
	defer unlock()

	// 廉价的纯内存校验拖到最后：语法错或目标越界时，审核与加锁全部白干
	items, err := parseSpec(rawSpec)
	if err != nil {
		return err
	}
	if err := checkLexicalScope(workspaceRoot, items); err != nil {
		return err
	}
	return commitFiles(ctx, workspaceRoot, items)
}
```

**[GOOD] 先在纯内存完成解析、去重与词法边界早返回，全部合法后再触发外部审核与加锁**

```go
func applySpec(ctx context.Context, workspaceRoot, rawSpec string) error {
	// 1. 廉价确定性校验前置：发现任何不合适立刻早返回，零外部调用、零锁竞争
	items, err := parseSpec(rawSpec)
	if err != nil {
		return err
	}
	if err := checkLexicalScope(workspaceRoot, items); err != nil {
		return err
	}

	// 2. 前置全部通过后再进入重操作
	if err := reviewClient.Approve(ctx, rawSpec); err != nil {
		return err
	}
	unlock := workspaceLock.Acquire(workspaceRoot)
	defer unlock()

	// 3. 副作用前仅做依赖实时磁盘状态的最小物理复核并提交
	return commitFiles(ctx, workspaceRoot, items)
}
```

### 例 2：落盘与重资源分配前先拦截静态权限与格式，并按上限流式限长

**[BAD] 先把完整流写入磁盘临时文件，再检查权限、格式和体积上限**

```go
func importArchive(ctx context.Context, actor Role, ext string, body io.Reader) error {
	// 重操作：先把可能几十 MB 的数据完整写入磁盘临时文件
	tmpPath, size, err := writeTempFile(body)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	// 这些纯内存条件本可在读第一个字节之前就早返回
	if !actor.CanImport() {
		return ErrForbidden
	}
	if ext != ".zip" {
		return ErrUnsupportedFormat
	}
	if size > maxArchiveBytes {
		return ErrPayloadTooLarge
	}
	return extractArchive(ctx, tmpPath)
}
```

**[GOOD] 零 I/O 条件最先拦截，随后限长流式读取并在超限时立刻中止**

```go
func importArchive(ctx context.Context, actor Role, ext string, body io.Reader) error {
	// 1. 零 I/O 条件最先拦截
	if !actor.CanImport() {
		return ErrForbidden
	}
	if ext != ".zip" {
		return ErrUnsupportedFormat
	}

	// 2. 限长流式读取，超过体积上限立即中止而不把超限数据全量落盘
	tmpPath, err := writeBoundedTempFile(body, maxArchiveBytes)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	return extractArchive(ctx, tmpPath)
}
```
