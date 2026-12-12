---
stage: logic
scope: 普通文件替换或追加，具体保证依赖平台、文件系统与打开模式
triggers:
  - 保存快照、替换文件或维护追加日志的长度、偏移与游标
  - 写入、刷盘、关闭、重命名或回滚失败后继续使用旧状态或直接重试
rule: 区分写入、对读者可见与确认持久化；失败后只从已知一致的位置恢复，状态不明时停止盲写。
---

# 文件提交、回滚与恢复

## 根本错因

把所有错误都解释成「从未写入」，或者把写入成功当成持久化成功，会导致半截文件、重复追加、数据空洞或内存游标领先于磁盘。

## 适用边界

单写者也需要核对提交点。是否需要串行化由[并发所有权](../architecture/concurrency-boundaries.md)判断。数据库事务、对象存储等按各自契约分析，不套普通文件流程。

## 审查要点

- 明确目标是读者看不到半成品、进程重启可恢复，还是断电后仍持久。核实目标平台对替换、目录同步和失败结果的保证；文件 `Sync` 与目录项持久化不是同一件事。
- 列出每个失败点：目标是否已变化、内存该如何对齐、能否安全重试、临时文件和句柄由谁清理。路径与文件类型安全实检归[校验边界](../architecture/validation-boundaries.md)。
- 追加前确认独占写入、打开模式和已提交尾部；部分写入和刷盘失败都可能改变文件。检查回滚后的长度、下一次写入位置和回滚失败后的停写路径。另核对崩溃重启如何识别未完成记录，不能依赖进程内回滚。

## 正反例对照

### 例 1：整文件替换与目录持久化

**[BAD]** 直接覆盖唯一快照，或把重命名后目录同步失败当作目标未变，按旧版本盲目重试。

**[GOOD]** 在已核实支持同目录原子替换和目录同步的文件系统上，按提交阶段判断：

| 阶段 | 动作与失败语义 |
|---|---|
| 替换前 | 同目录创建临时文件，完整写入、刷盘、关闭，逐步检查错误。失败则关闭并清理临时文件，不推进目标版本。 |
| 替换时 | 用平台承诺的替换操作发布。调用失败时按该平台契约判断结果；结果不明先核对目标版本。 |
| 替换成功后 | 新目标已可见。要求断电持久时同步父目录；若同步失败，报告「已替换，持久性未确认」，对齐可见版本或暂停并重新读取，不能宣称已回滚。 |

**[EXCEPTION]** Go `os.Rename` 在非 Unix 平台即使同目录也不保证原子性。Windows 等平台先查可用原语与目录同步支持；无法满足目标保证时明确限制，不以同名 API 推断相同语义。

### 例 2：追加失败后恢复文件尾

**[BAD]** 未确认刷盘成功就推进长度。即便失败时另加截断，也不会自动把普通 `Write` 的位置退回文件尾。

```go
n, err := l.file.Write(line)
l.size += int64(n)
if err != nil {
	return err
}
return l.file.Sync()
```

**[GOOD]** 单写者、非 `O_APPEND`、可截断的普通文件，`size` 初始等于已确认的文件长度，所有写入均用 `WriteAt`。写入或刷盘失败时截断并同步回滚；恢复失败则停写，交给重新打开时的恢复流程。

```go
func (l *Log) Append(line []byte) error {
	if l.broken {
		return ErrLogNeedsRecovery
	}
	start := l.size
	n, err := l.file.WriteAt(line, start)
	if err == nil {
		err = l.file.Sync()
	}
	if err == nil {
		l.size = start + int64(n)
		return nil
	}

	rollbackErr := l.file.Truncate(start)
	if rollbackErr == nil {
		rollbackErr = l.file.Sync()
	}
	if rollbackErr != nil {
		l.broken = true
		return errors.Join(err, rollbackErr)
	}
	return err
}
```

**[EXCEPTION]** `Truncate` 只改长度，不改读写位置。若继续用普通非追加 `Write`，回滚还须恢复并核验写入位置；`O_APPEND` 句柄不能使用 Go `WriteAt`。存在其他写者时，不可按本地旧长度截断别人的数据。
