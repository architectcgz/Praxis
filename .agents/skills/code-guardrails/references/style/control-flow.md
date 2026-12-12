---
stage: style
scope: universal
triggers:
  - 出现多层 if/else 嵌套、倒置回调闭包或难追踪的循环退出路径
  - 反直觉的状态跳转或兼容分支缺乏意图说明
rule: 在不改变既有语义和求值顺序的前提下简化分支与循环，解释反直觉的状态跳转。
---

# 控制流清晰度、扁平早返回与平铺循环

## 根本错因

局部控制流难读与脆弱通常来自四类写法惯性：
1. **金字塔嵌套与重叠外层判断**：把多个 `if` 逐层套在主逻辑外侧，掩盖真实退出路径并藏匿与下层返回值语义重叠的冗余长度检查；
2. **包内回调控制反转**：同文件私有辅助函数之间传修改外层缓冲的可变状态闭包，把线性的“转换 -> 分组 -> 刷出”撕裂成上下跳跃的隐式状态变更；
3. **滞后校验**：把非法角色/前提检查拖到庞大分支尾部，让非法输入白走完整分支并衍生分支内零散补丁；
4. **哑谜边缘分支**：中间步骤可能令前文前提回退（如恢复逻辑把非空文件截断回 0 字节）或实现有意放宽某项约束，却缺少交代“为什么”的根因注释，极易在日后重构时被误删或误判。

## 适用边界

只判断等价写法。分支是否必要归[内部防御](../architecture/internal-over-validation.md)，重排校验和副作用归[失败顺序](../logic/fail-fast-by-cost.md)，布尔名称归[语义命名](./semantic-naming.md)。例子中同时改善的其他问题不在此重复报告。

## 审查要点

- 已有且必要的退出条件优先用早返回表达，保持正常主路径在最外层缩进；不为追求扁平而新增空值分支或跳过清理。
- 同文件私有辅助函数之间优先采用**无副作用单步纯函数 + 顶层平铺主循环显式聚合**，禁止传可变状态闭包制造无必要控制反转（仅流式推送、异步订阅、跨模块解耦，或有界并发调度等需要由调度器控制执行时机的原语才用回调）。
- 对反直觉边缘分支及有意放宽的解析/契约约束（如反序列化有意忽略未知字段），必须写明交代“为什么”的根因注释。

## 正反例对照

### 例 1：扁平早返回、消除重叠长度判断、业务布尔命名与反直觉根因注释

**[BAD] 金字塔嵌套、重复判 `Size() > 0`、泛化 `ok` 且未交代截断回 0 字节的前提**

```go
func openLogFile(ctx context.Context, path, backupDir string) (*Log, *Header, error) {
	file, err := openFile(ctx, path)
	if err != nil { return nil, nil, err }
	var header *Header
	if file.Size() > 0 {
		if err := file.RecoverTail(ctx, backupDir); err != nil {
			_ = file.Close(); return nil, nil, err
		}
		if file.Size() > 0 {
			rec, ok, err := file.ReadFirstLine(ctx)
			if err != nil { _ = file.Close(); return nil, nil, err }
			if ok {
				decoded, err := decodeHeader(rec.Data)
				if err != nil { _ = file.Close(); return nil, nil, err }
				header = &decoded
			}
		}
	}
	return &Log{file: file}, header, nil
}
```

**[GOOD] 零嵌套早返回、去掉冗余长度判断、用 `hasLine` 命名并注释反直觉状态跃迁**

```go
func openLogFile(ctx context.Context, path, backupDir string) (*Log, *Header, error) {
	file, err := openFile(ctx, path)
	if err != nil { return nil, nil, err }
	if file.Size() == 0 {
		return &Log{file: file}, nil, nil
	}
	if err := file.RecoverTail(ctx, backupDir); err != nil {
		_ = file.Close(); return nil, nil, err
	}
	rec, hasLine, err := file.ReadFirstLine(ctx)
	if err != nil { _ = file.Close(); return nil, nil, err }
	// 首行写到一半崩溃时，RecoverTail 会将该半行截断回 0 字节，此时按空日志返回。
	if !hasLine {
		return &Log{file: file}, nil, nil
	}
	header, err := decodeHeader(rec.Data)
	if err != nil { _ = file.Close(); return nil, nil, err }
	return &Log{file: file}, &header, nil
}
```

### 例 2：平铺主循环 + 单步纯函数入口早返回，替代同文件状态闭包回调

**[BAD] 同文件传可变状态闭包制造控制反转，且角色校验滞后到 `switch` 尾部**

```go
func encodeContext(entries []Entry) ([]Message, error) {
	var curRole string
	var content, results []json.RawMessage
	var out []Message
	flush := func() { /* 合并并写入 out */ }
	appendBlock := func(role string, raw json.RawMessage, isResult bool) {
		if role != curRole { flush(); curRole = role }
		if isResult { results = append(results, raw) } else { content = append(content, raw) }
	}
	for _, entry := range entries {
		if err := encodeEntry(entry, appendBlock); err != nil { return nil, err }
	}
	flush()
	return out, nil
}

func encodeEntry(entry Entry, appendBlock func(string, json.RawMessage, bool)) error {
	for _, block := range entry.Blocks {
		role := string(entry.Role)
		switch block.(type) {
		case TextBlock:
			if entry.Role == RoleTool { return errors.New("tool role requires tool results") }
		case ToolResultBlock:
			role = "user"
		}
		if role != "user" && role != "assistant" { return errors.New("unsupported message role") }
		appendBlock(role, raw, isResult)
	}
	return nil
}
```

**[GOOD] 顶层平铺遍历与聚合，单步纯函数在入口第一时间校验并早返回**

```go
func encodeContext(entries []Entry) ([]Message, error) {
	var curRole string
	var content, results []json.RawMessage
	var out []Message
	flush := func() { /* 合并并写入 out */ }

	for _, entry := range entries {
		for _, block := range entry.Blocks {
			encoded, keep, err := encodeBlock(entry.Role, block)
			if err != nil { return nil, err }
			if !keep { continue }
			if encoded.role != curRole { flush(); curRole = encoded.role }
			if encoded.isResult { results = append(results, encoded.raw) } else { content = append(content, encoded.raw) }
		}
	}
	flush()
	return out, nil
}

func encodeBlock(entryRole Role, block Block) (encodedBlock, bool, error) {
	// 入口早返回：先拦截非法角色与 tool 角色的非回执块，后续分支零重复判断
	switch entryRole {
	case RoleUser, RoleAssistant:
	case RoleTool:
		if _, ok := block.(ToolResultBlock); !ok {
			return encodedBlock{}, false, errors.New("tool role requires tool results")
		}
	default:
		return encodedBlock{}, false, errors.New("unsupported message role")
	}
	return encodedBlock{role: msgRole, raw: raw, isResult: isResult}, true, nil
}
```
