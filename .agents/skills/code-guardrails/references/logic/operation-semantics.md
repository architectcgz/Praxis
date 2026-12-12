---
stage: logic
scope: universal
triggers:
  - 设计资源的创建/打开/查询入口，或用布尔开关参数（如 createIfMissing）驱动流程分流
  - 在只读查询或普通读取路径中隐式触发写入、创建或损坏修复副作用
rule: 入口应明确承诺副作用和失败结果，不用隐式开关混淆独立的读写契约。
---

# 操作边界与单一语义

## 根本错因

为“少写一个方法或少改几处调用方”把副作用方向与失败契约截然不同的操作揉进同一个入口，并用 `createIfMissing bool` 等开关参数强行分流，会导致三类隐蔽逻辑缺陷：
1. 本应报 `not_found` 的非法 ID 查询因暗藏创建副作用而在磁盘静默造出孤儿脏数据；
2. 本应报 `conflict` 的重复创建因混入打开逻辑而被静默吞掉；
3. 把 99% 常规路径与 1% 异常恢复路径揉进同一套多布尔标志扫描状态机，迫使维护者同时追踪多个交叉状态。

## 适用边界

只判断调用者请求的是哪种操作，不负责落盘怎样提交或恢复，后者见[文件持久化](./file-persistence.md)。

**[EXCEPTION]** 业务本身要求原子地「获取或创建」时，明确表达该语义并核实并发保证，不能拆成先查询再创建。仅影响展示、不改变副作用和失败契约的布尔参数也不是此类问题。

## 审查要点

- **动词与副作用 1:1 严格对齐**：`Create` 专职排他新建（已存在即报冲突、失败回滚清理）；`Open` / `Get` / `Read` 只消费已有资源（缺失报 `not_found`），严禁在打开或查询路径隐式附带创建副作用。
- **识别改变操作契约的开关**：看到 `createIfMissing`、`allowFallback`、`withRecovery` 时对比各分支的可见结果。确属独立操作才拆分入口。
- **正常路径与罕见异常恢复分离**：冷启动或加载场景优先复用标准读取原语处理常规态；仅在确实检测到未收尾异常时，才进入独立恢复函数。

## 正反例对照

### 例 1：显式拆分 `Create` 与 `Open`，拒绝 `createIfMissing` 开关

**[BAD] 同一入口混杂新建与打开，调用方无法从名称感知建文件副作用且丢失冲突契约**

```go
func openLog(ctx context.Context, path string, createIfMissing bool) (*LogHandle, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if !createIfMissing {
			return nil, ErrNotFound
		}
		if err := createEmptyFile(path); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return openExisting(ctx, path)
}

// 名称只承诺 Open，实际可能静默留下孤儿空文件，且掩盖重复创建冲突
func (s *Store) OpenAgent(ctx context.Context, id string) error {
	_, err := s.openLog(ctx, s.pathOf(id), true)
	return err
}
```

**[GOOD] 显式拆分为 `Create` 与纯粹 `Open`，各自守住 `conflict` 与 `not_found` 契约**

```go
// CreateAgent 专职排他新建：已存在报 conflict，后续打开失败回滚清理新建的空文件
func (s *Store) CreateAgent(ctx context.Context, id string) error {
	path := s.pathOf(id)
	if err := createExclusiveFile(path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrConflict
		}
		return err
	}
	handle, err := openExisting(ctx, path)
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return s.attach(id, handle)
}

// OpenAgent 只打开已有资源：缺失明确返回 not_found，零隐式创建副作用
func (s *Store) OpenAgent(ctx context.Context, id string) error {
	_, err := s.openExistingAgent(ctx, id)
	return err
}
```

### 例 2：正常路径复用标准读取原语，罕见异常恢复独立拆出

**[BAD] 正常分页与崩溃恢复揉进同一扫描循环，维护多套交叉布尔标志并重写裁切**

```go
func loadAndRecover(ctx context.Context, file *LogFile, limit int) (Totals, Page, error) {
	isFirst, needsRecovery, foundPrevSummary := true, false, false
	err := file.ScanBackward(ctx, func(rec Record) (bool, error) {
		if isFirst { /* 判断尾部是否未收尾，改写 needsRecovery */ }
		if !needsRecovery { /* 收集常规分页 */ }
		if !foundPrevSummary { /* 累加崩溃增量并查找上一次汇总 */ }
		return true, nil
	})
	return totals, trimPage(combined, limit), err
}
```

**[GOOD] 正常态一趟复用标准分页读取，仅异常未收尾路径进入独立恢复函数**

```go
page, err := log.ReadBackward(ctx, agentID, nil, defaultLimit)
if err != nil || len(page.Entries) == 0 {
	return loaded, err
}
if last := page.Entries[len(page.Entries)-1]; last.Kind == KindRunSummary {
	loaded.Totals, loaded.FirstPage = last.RunSummary.Total, page
	return loaded, nil
}
// 仅罕见崩溃未收尾路径触发独立恢复并刷新首屏
if err := recoverUnfinishedTail(ctx, log, page); err != nil {
	return loaded, err
}
loaded.FirstPage, err = log.ReadBackward(ctx, agentID, nil, defaultLimit)
return loaded, err
```
