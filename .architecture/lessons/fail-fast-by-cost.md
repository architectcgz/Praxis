---
archived: true
archived_to: [code-guardrails]
---

# 按代价由轻到重早返回：前置廉价拦截，避免无效重操作

## 核心思考方式 / 根因

任何处理链路都由不同代价的步骤组成：纯内存判断（微秒级） -> 本地磁盘或数据库查询（毫秒级） -> 加锁排队、网络 RPC、外部模型或接口调用、大文件读写与人工交互（百毫秒到分钟级，且常伴随配额消耗或副作用）。

常见失误是没有按“代价由轻到重”组织控制流：把明明在前面靠纯内存就能判定不合适的条件，拖到重操作之后才检查；或者仅仅因为最终执行前还需要做一次实时状态核验，就把所有静态校验一股脑推到链路末尾。结果是注定失败的请求仍然白白触发重操作，浪费吞吐、外部配额、锁资源与用户注意力。

**第一性问题**：在进入下一个更重的操作之前，所有**凭借当前已有信息就能低成本确定不合适**的条件，是否都已经早返回了？

## 落地拆分 / 判断标准

1. **按代价由轻到重分层拦截**
   - **纯内存层**：参数非空、类型与范围、语法解析、词法边界、批量项去重、静态角色与权限；
   - **轻量状态层**：本地缓存或低成本元数据检查；
   - **重操作层**：大块磁盘 I/O、加锁与事务、网络 RPC、外部服务调用、人工确认及真实副作用。
2. **发现不合适立刻早返回**
   - 只要当前层已经能确定请求不成立，直接返回明确错误，绝不把注定失败的输入继续交给更重的步骤。
3. **补齐前置所需的最小只读上下文**
   - 如果前置阶段之所以没法早返回，只是因为缺少某个只读约束（如允许目录范围、配额上限、调用方权限），应显式传入这份只读上下文，而不是被迫把廉价检查推迟到重操作之后。
4. **不要用“后面还要实时核验”当借口推迟廉价拦截**
   - 当外部状态在等待或并发窗口内可能变化时（如并发版本号变更、磁盘链接被替换），副作用前仍应做最小化的实时复核；但静态、确定性的失败条件必须在重操作之前拦死，两层各司其职、互不替代。

## 常见反模式

- **先干重活再查轻条件**：先加锁、先查库、先调远端接口、先落临时文件或先弹窗等待确认，执行到一半才发现输入格式非法、越界或权限不符。
- **为了“集中校验”把轻检查拖到末尾**：以“反正在最终执行前还要查一次真实状态”为由，放弃前置的廉价确定性拦截，让必败请求空跑整条链路。
- **吞掉上下文导致无法早返回**：前置校验接口只接收原始参数、不传入只读边界约束，迫使所有依赖边界的廉价判断全部下沉到重操作阶段。

## 正反案例对照

### 案例 1：先调外部服务与加锁，后做纯内存语法和边界校验

**[BAD] 把轻量的解析与越界判断拖到外部审核与加锁之后，必败请求空耗外部调用与锁资源**

```go
func applySpec(ctx context.Context, workspaceRoot, rawSpec string) error {
	// 重操作 1：外部审核或人工确认
	if err := reviewClient.Approve(ctx, rawSpec); err != nil {
		return err
	}
	// 重操作 2：获取工作区互斥锁
	unlock := workspaceLock.Acquire(workspaceRoot)
	defer unlock()

	// 廉价的纯内存校验拖到最后才做：语法错或目标越界时，审核与加锁全部白干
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

**[GOOD] 先在纯内存完成解析、去重与词法边界早返回，全部合法后再进入外部审核与加锁**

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

	// 2. 只有前置全部合法才触发重操作
	if err := reviewClient.Approve(ctx, rawSpec); err != nil {
		return err
	}
	unlock := workspaceLock.Acquire(workspaceRoot)
	defer unlock()

	// 3. 副作用前仅做依赖实时磁盘状态的最小物理复核并提交
	return commitFiles(ctx, workspaceRoot, items)
}
```

### 案例 2：先读大文件并创建临时资源，后检查轻量配额与权限

**[BAD] 先读取完整请求体并落盘，再判断调用方权限和文件类型上限**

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

**[GOOD] 先拦权限与格式，再按上限流式限长读取，任一条件不合立刻早返回**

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
