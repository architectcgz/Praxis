---
stage: logic
scope: 使用结构化错误码的对外契约，或一次操作产生多个失败的清理路径
triggers:
  - 编写错误码映射、上游错误脱敏、超时/取消分类或清理/关闭阶段的次错处理
  - 向外暴露错误参数、原始上游响应体或捕获关闭错误覆盖主业务错误
rule: 错误出站必须归一为稳定错误码并严格脱敏，区分超时/取消/契约错，清理次错绝不覆盖主错误。
---

# 错误契约、脱敏边界与主次错保留

## 根本错因

错误处理链上最常见的三类契约违背是：
1. 把用户输入原文、密钥、上游响应正文或底层原始异常文本塞进出站错误参数，造成敏感信息泄露并破坏消费方的结构化错误契约；
2. 关闭、清理或回滚路径返回的次要错误直接覆盖了真正的主错误，抹掉故障根因；
3. 存储唯一约束冲突与文件/数据损坏混为一谈，或在检测到数据损坏时直接覆写/删除原文件，导致现场证据丢失与消费端误判。

## 适用边界

只判断错误如何保留、分类与输出。错误是在何时产生、是否应该取消或恢复，由对应操作规则判断。不要把出口白名单复制到每个内部错误构造器。

## 审查要点

- 出站稳定错误码严格对齐项目错误协议，附加参数仅允许对应白名单安全脱敏字段（严禁泄露用户输入原文、密钥、上游响应正文或原始底层异常消息）。
- **主错误优先**：清理、关闭或回滚阶段产生的次要错误通过组合错误（如 `errors.Join` / suppressed exception）附带保留，严禁次错覆盖主错。
- 精确区分“冲突”（如唯一/主键约束冲突）与“损坏”（如磁盘格式损坏或结构缺失）；检测到持久化损坏时**保留原文件不动**以便诊断与恢复，不静默清空覆写。

## 正反例对照

### 例 1：白名单脱敏参数 + 主错误优先并组合保留关闭次错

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

**[GOOD] 出站参数仅携带脱敏白名单键，主错优先并通过组合错误保留关闭次错**

```go
func writeRecord(path string, resource string, data []byte) (err error) {
	f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if openErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, openErr)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	if _, writeErr := f.Write(data); writeErr != nil {
		return NewError(ErrStorageError, map[string]any{ErrParamResource: resource}, writeErr)
	}
	return nil
}
```
