---
stage: logic
scope: 使用结构化错误码的对外契约，或一次操作产生主次多个失败的路径
triggers:
  - 编写错误码映射、上游错误脱敏、超时/取消分类、清理/关闭次错处理，或使用 Go %w / %v / errors.Join 组合错误
  - 向外暴露错误参数、原始上游响应体，捕获关闭错误覆盖主错，或用 errors.Join 把诊断次错/取消错并入主错链污染上游 errors.Is
rule: 错误出站必须归一为稳定错误码并严格脱敏；主错决定控制流契约，仅平级或无分支冲突时才用多错合并，诊断次错不得覆盖主错或污染错误链匹配。
---

# 错误契约、脱敏边界与主次错保留

## 根本错因

错误处理链上最常见的四类契约违背是：
1. 把用户输入原文、密钥、上游响应正文或底层原始异常文本塞进出站错误参数，造成敏感信息泄露并破坏消费方的结构化错误契约；
2. 关闭、清理或回滚路径返回的次要错误直接覆盖了真正的主错误，抹掉故障根因；
3. 把「主错 + 诊断次错」误当成「平级多错」合并进同一个可穿透错误链（例如 Go 中对主错与 `context.Canceled` 使用 `errors.Join` 或双 `%w`），导致 `errors.Is` 对任意分支都返回 `true`，次错被提升为一等公民并污染上层所有控制流分支；
4. 存储唯一约束冲突与文件/数据损坏混为一谈，或在检测到数据损坏时直接覆写/删除原文件，导致现场证据丢失与消费端误判。

## 适用边界

只判断错误如何包装、保留、分类与输出。某个失败是否本应由上游消化或收窄返回类型而非上抛通用 `error`，先看[上游契约](../architecture/upstream-contract-narrowing.md)；错误何时产生、取消信号在哪检查，分别由对应操作规则与[取消边界](./cancellation-boundaries.md)判断。不要把出口白名单复制到每个内部错误构造器。

## 审查要点

- 出站稳定错误码严格对齐项目错误协议，附加参数仅允许对应白名单安全脱敏字段（严禁泄露用户输入原文、密钥、上游响应正文或原始底层异常消息）。
- **主错误优先**：清理、关闭或回滚阶段产生的次要错误绝不能覆盖主错。
- **区分「平级多错」与「主错 + 诊断次错」（Go 重点核对 `%w`、`%v` 与 `errors.Join`）**：
  - `%w` 与 `errors.Join` 会将错误挂入 `Unwrap` 链，属于**向调用方承诺的匹配契约**（`errors.Is` 命中任一分支即返回 `true`）；`%v` 仅格式化为错误文本用于日志排障，**不进入** `Unwrap` 链；
  - 仅在真正**平级且调用方不区分主次**的聚合场景（如批量关闭多个资源、多个只读观察钩子报错），或次错与主错同级且不会干扰上层 `errors.Is` 分支时，才使用 `errors.Join`；
  - 当明确存在主次之分、且次错可能命中上层控制流哨兵错（尤其是 `context.Canceled`、`context.DeadlineExceeded` 或不同优先级的业务码）时，**只对主错使用 `%w`，次错用 `%v` 附入错误文案（或在产生边界记一次日志）**，防止每层调用方被迫写复杂的复合错优先级防守。
- 精确区分“冲突”（如唯一/主键约束冲突）与“损坏”（如磁盘格式损坏或结构缺失）；检测到持久化损坏时**保留原文件不动**以便诊断与恢复，不静默清空覆写。

## 正反例对照

### 例 1：白名单脱敏参数 + 主错误优先并保留关闭次错

前提：`Write` 失败时对外契约主错明确为 `ErrStorageError`；`Close` 同为底层文件 I/O 次错，仅用于诊断留痕，不能覆盖 `Write` 主错。

**[BAD] 出站参数泄露原始异常文本与用户输入，且 `Close` 次错覆盖写盘主错**

```go
func writeRecord(path string, userInput string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return NewError(ErrStorageError, map[string]any{"raw": err.Error(), "input": userInput}, err)
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); closeErr != nil {
		return closeErr // 吞掉了可能更关键的 Write 主错
	}
	return err
}
```

**[GOOD] 出站参数仅携带脱敏白名单键，主错保留在 `%w` 链、关闭次错以 `%v` 留痕不覆盖主错**

```go
func writeRecord(path string, resource string, data []byte) (err error) {
	f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if openErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, openErr)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			if err == nil {
				err = NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, closeErr)
			} else {
				err = fmt.Errorf("%w (close failed: %v)", err, closeErr)
			}
		}
	}()
	if _, writeErr := f.Write(data); writeErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, writeErr)
	}
	return nil
}
```

### 例 2（Go）：主次错与控制流哨兵错（如 `context.Canceled`）并存时隔离错误链

前提：外层 `ctx` 取消触发收尾落盘，但落盘发生磁盘 I/O 故障；按契约存储故障为主错，原取消原因仅保留诊断上下文，上游存在 `errors.Is(err, context.Canceled)` 分支。

**[BAD] 用 `errors.Join` 把取消错并入主错链，导致上游按 `errors.Is` 误判为纯取消并吞掉存储故障**

```go
func persistInterrupted(writeErr error, cancelErr error) error {
	storageErr := NewError(ErrExecutionStorageError, nil, writeErr)
	return errors.Join(storageErr, cancelErr) // errors.Is(err, context.Canceled) 为 true！
}

// 上游调用方
if errors.Is(err, context.Canceled) {
	return ctx.Err() // 误命中，storageErr 被静默丢弃
}
```

**[GOOD] 主错用 `%w` 保持错误链契约，次错用 `%v` 保留完整日志上下文，不污染上游分支**

```go
func persistInterrupted(writeErr error, cancelErr error) error {
	storageErr := NewError(ErrExecutionStorageError, nil, writeErr)
	return fmt.Errorf("%w (during: %v)", storageErr, cancelErr)
}

// 上游调用方
// errors.Is(err, ErrExecutionStorageError) == true
// errors.Is(err, context.Canceled) == false -> 不会误伤取消分支，日志仍完整包含 cancelErr 文本
```

**[EXCEPTION] 真正平级的多错聚合适用 `errors.Join`**

如 `AfterToolExecution` 依次执行多个观察钩子并汇总失败，或 `CloseAll` 关闭多个句柄且调用方不按子错做冲突的控制流分支时，各子错地位平等，使用 `errors.Join(errs...)` 合理。
