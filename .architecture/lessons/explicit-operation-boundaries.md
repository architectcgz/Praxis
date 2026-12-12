---
archived: true
archived_to: [code-guardrails]
---

# 操作边界与单一语义：拒绝为省事把不同生命周期逻辑揉在一起

## 核心思考方式 / 根因

写代码时很容易出于“少定义一个方法、少改几处调用方、少写一段分支”的省事心态，把语义、副作用或失败契约截然不同的多段逻辑揉进同一个函数，再通过 `createIfMissing bool`、`strict bool` 或多个局部布尔标志在内部强行分流。

这种“合并省事”看似减少了接口数量，实则破坏了调用契约与代码可读性：

- **掩盖真实错误**：原本应返回 `not_found` 的非法 ID 查询，因混入了隐式创建逻辑而静默造出脏数据；原本应返回 `conflict` 的重复创建，因混入了打开逻辑而被静默吞掉；
- **膨胀局部状态复杂度**：把 99% 的常规路径与 1% 的异常恢复路径揉进同一套循环状态机，迫使阅读者同时追踪多个交叉布尔变量；
- **制造名实不符的抽象**：当一个载体或函数承担了超出其名称承诺的职责（如名为 `Open` 却会创建文件、名为 `Writer` 却负责反向读取），代码语义就会持续误导后续维护者。

**第一性问题**：几个分支的**副作用方向与失败契约**是否完全一致？只要一方期望“不存在即报错”、另一方期望“已存在即冲突”，或一方是纯净读取、另一方包含写入恢复副作用，它们就天然属于不同操作，必须拆开。

## 落地拆分 / 判断标准

1. **动词与副作用 1:1 严格对齐**：`Create` 只负责排他新建（已存在报 `conflict`，失败回滚）；`Open` / `Get` / `Read` 只消费已存在资源（缺失报 `not_found`），严禁在打开或查询路径中隐式附带创建副作用。
2. **警惕驱动主流程的布尔开关参数**：函数参数中出现 `createIfMissing bool`、`allowFallback bool`、`withRecovery bool` 等用于切换核心行为语义的开关，通常意味着两个独立操作被强行拼在了一起，应拆为两个语义明确的方法。
3. **共享纯底层原语，而非共享混杂入口**：多个操作有公共子步骤时，抽出单一语义的底层辅助函数（例如只管打开的 `openExistingFile`），让上层 `Create` 与 `Open` 各自显式编排，而不是把所有情况塞进一个带开关的万能入口。
4. **常规路径优先复用标准原语，异常恢复独立收口**：冷启动或加载场景下，优先直接调用标准读取方法处理绝大多数正常态；仅当确实检测到异常未收尾状态时，再进入独立的恢复函数，避免在正常路径里维护多套并行状态机。
5. **载体命名覆盖真实读写边界**：同时承担读与写的独占文件句柄，应直接命名为反映其真实边界的 `File` 或 `Handle`，避免沿用片面的 `Writer` 名称。

## 常见反模式

- **“万能 Open”暗藏创建副作用**：用 `OpenAgent(id)` + `createIfMissing` 同时承接“懒打开已有历史文件”和“为新成员新建文件”，导致外部误传不存在的 ID 时在磁盘静默留下孤儿空文件，且无法区分重复创建冲突。
- **单函数多状态机大杂烩**：在冷加载函数中手写一套包含 `isFirst`、`needsRecovery`、`foundPrevSummary` 与手写分页裁切的复杂扫描状态机，而不是直接复用已有的分页读取方法处理正常态、只在尾部异常时触发恢复。
- **单向命名承载双向职责**：句柄结构体同时提供 `Append`、`ReadFirstLine`、`ScanBackward` 却命名为 `Writer`，造成调用处出现 `mainWriter.ReadFirstLine()` 这类语义冲突。

## 正反案例对照

### 案例 1：拆分资源的创建与打开，拒绝 `createIfMissing` 开关

**[BAD] 把“新建资源”和“打开已有资源”揉进同一个带布尔开关的 `open` 函数**

```go
func openAgentLogFile(ctx context.Context, path string, createIfMissing bool) (*agentLog, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if !createIfMissing {
			return nil, ErrNotFound
		}
		if err := createEmptyFile(ctx, path); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return openAndReadHeader(ctx, path)
}

// 调用方无法从 OpenAgent 这个名字看出它可能会静默创建磁盘文件，也无法拦截重复创建冲突。
func (l *SessionLog) OpenAgent(ctx context.Context, agentID string) error {
	_, err := l.getOrOpenAgent(ctx, agentID, true)
	return err
}
```

**[GOOD] 显式拆分为 `CreateAgent` 与纯粹的 `OpenAgent`，各自守住冲突与缺失契约**

```go
// CreateAgent 专职新建：已存在即返回 conflict，后续打开失败则回滚清理新建的空文件。
func (l *SessionLog) CreateAgent(ctx context.Context, agentID string) error {
	if l.hasAgent(agentID) {
		return ErrConflict
	}
	path := l.agentPath(agentID)
	if err := createExclusiveFile(ctx, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrConflict
		}
		return err
	}
	file, err := openFile(ctx, path)
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return l.attachNewAgent(agentID, path, file)
}

// OpenAgent 严格只承载打开语义：只打开已存在文件，缺失明确返回 not_found。
func (l *SessionLog) OpenAgent(ctx context.Context, agentID string) error {
	_, err := l.openExistingAgent(ctx, agentID)
	return err
}
```

### 案例 2：正常加载直接复用标准读取方法，罕见恢复逻辑独立拆出

**[BAD] 把正常分页与崩溃恢复揉进同一个多布尔标志扫描循环**

```go
func recoverAndLoad(ctx context.Context, file *LogFile, limit int) (Totals, Page, error) {
	isFirst := true
	needsRecovery := false
	foundPrevSummary := false
	// 同一回调里交织正常分页收集、崩溃增量统计、上一汇总查找与手写内存裁切...
	err := file.ScanBackward(ctx, func(rec Record) (bool, error) {
		if isFirst {
			// ...
		}
		if !needsRecovery {
			// ...
		}
		if !foundPrevSummary {
			// ...
		}
		return true, nil
	})
	// 后续还要手动拼接补写条目并重新实现一套分页裁切逻辑
	return totals, trimPage(combined, limit), err
}
```

**[GOOD] 正常态直接复用 `ReadBackward` 一趟拿齐首屏与汇总，异常态才进入独立恢复函数**

```go
page, err := sessionLog.ReadBackward(ctx, mainAgentID, nil, defaultPageLimit)
if err != nil {
	return nil, err
}
if len(page.Entries) == 0 {
	return loaded, nil
}
last := page.Entries[len(page.Entries)-1]
if last.Kind == KindRunSummary {
	loaded.LastOutcome = last.RunSummary.Outcome
	loaded.Totals = last.RunSummary.Total
	loaded.FirstPage = page
	return loaded, nil
}

// 仅罕见异常未收尾路径才进入独立恢复并刷新首屏，正常路径零多余状态机。
total, err := recoverMainFromPage(ctx, mainLog, page)
if err != nil {
	return nil, err
}
loaded.FirstPage, err = sessionLog.ReadBackward(ctx, mainAgentID, nil, defaultPageLimit)
```
