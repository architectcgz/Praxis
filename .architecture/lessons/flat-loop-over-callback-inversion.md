---
archived: true
archived_to: [code-guardrails]
---

# 平铺线性循环替代回调控制反转：纯函数做单步转换，主循环显式聚合并前置早返回

## 核心思考方式 / 根因

在重构多趟遍历为单趟聚合时，很容易陷入一种“回调控制反转”的惯性：外层函数定义带可变状态的闭包（如 `appendBlock`），再把闭包传进下层遍历函数 `encodeEntry(..., appendBlock)`。这样虽然消除了中间切片分配，却把原本线性的“解码 -> 分组 -> 刷新”撕裂成上下两段互相跳跃的代码：读外层看不到什么时候触发 `append`，读内层又看不到 `append` 会改写哪些外层缓冲并触发 `flush`。

与此同时，单步转换函数内部若把角色或前置合法性校验拖到庞大 `switch` 之后再统一判断，不仅会让非法输入白白走完整个编码分支，还会在各个 `case` 里衍生出零散的局部角色补丁。

**第一性问题**：下层辅助函数能否退化为**无副作用的单步纯函数**（只返回转换后的单个结果或跳过标记），把循环、状态聚合和刷出全部平铺在顶层函数里？单步函数的非法前置条件能否在入口第一段直接早返回？

## 落地拆分 / 判断标准

1. **纯函数只做单步转换，顶层循环掌控聚合状态**：当外层需要对元素做分组、合并、缓冲刷新时，下层函数只负责单条转换（如 `encodeBlock(...) (encodedBlock, keep bool, err error)`），严禁把带状态变更的 `append` / `emit` 闭包塞进下层辅助函数。
2. **让状态流转在同一个屏幕内从上到下平铺**：遍历、跳过、角色切换触发 `flush`、追加到对应缓冲全部写在顶层主循环内，读者无需在闭包定义处和调用处之间来回跳转。
3. **前置合法性校验一律放在入口早返回**：在进入 `switch` 分派和字段构造之前，先用一段紧凑的前置校验拦截所有非法角色、非法组合或缺失前提，让后续主逻辑建立在明确已验证的不变量之上，消除尾部兜底重检与分支内零散补丁。
4. **仅在真正需要跨边界解耦时才使用回调**：回调适用于流式推送、异步事件订阅或跨包解耦；同文件内部的两个私有函数之间优先用直接返回值和平铺循环，而不是闭包回调。

## 常见反模式

- **包内私函数传状态闭包**：`encodeContext` 把修改局部 `role`/`content`/`toolResults` 的 `appendBlock` 闭包传给同文件的 `encodeEntry`，把简单双层循环拆成隐式控制反转。
- **先干活后验身份（滞后校验）**：先进入上百行 `switch block` 构造 DTO、遍历切片，到函数末尾才检查 `if messageRole != "user" && messageRole != "assistant"`，导致非法角色浪费计算且分支内还要重复补写 `if entryRole == RoleTool`。

## 正反案例对照

### 案例 1：消息编码器去掉内部 `append` 回调，改为平铺主循环 + 单步纯函数入口早返回

**[BAD] 通过状态闭包把聚合逻辑隐藏进下层函数，且角色校验分散在分支与函数末尾**

```go
func encodeContext(entries []Entry) ([]Message, error) {
	var currentRole string
	var content, toolResults []json.RawMessage
	var messages []Message

	flush := func() { /* 合并并写入 messages */ }
	appendBlock := func(role string, raw json.RawMessage, isToolResult bool) {
		if role != currentRole {
			flush()
			currentRole = role
		}
		if isToolResult {
			toolResults = append(toolResults, raw)
		} else {
			content = append(content, raw)
		}
	}

	for _, entry := range entries {
		// 闭包控制反转：外层看不到何时追加、内层看不到状态变更
		if err := encodeEntry(entry, appendBlock); err != nil {
			return nil, err
		}
	}
	flush()
	return messages, nil
}

func encodeEntry(entry Entry, appendBlock func(string, json.RawMessage, bool)) error {
	for _, block := range entry.Blocks {
		role := string(entry.Role)
		switch b := block.(type) {
		case TextBlock:
			if entry.Role == RoleTool {
				return errors.New("tool role requires tool results")
			}
			// ...
		case ToolResultBlock:
			role = "user"
			// ...
		}
		// 滞后校验：直到 switch 结束后才发现 role 非法
		if role != "user" && role != "assistant" {
			return errors.New("unsupported message role")
		}
		appendBlock(role, raw, isToolResult)
	}
	return nil
}
```

**[GOOD] 顶层平铺遍历与聚合，单步纯函数 `encodeBlock` 在入口第一时间校验角色并早返回**

```go
type encodedBlock struct {
	role       string
	raw        json.RawMessage
	toolResult bool
}

func encodeContext(entries []Entry) ([]Message, error) {
	var currentRole string
	var content, toolResults []json.RawMessage
	var messages []Message
	flush := func() { /* 合并 toolResults 与 content 后写入 messages */ }

	for _, entry := range entries {
		for _, block := range entry.Blocks {
			encoded, keep, err := encodeBlock(entry.Role, block)
			if err != nil {
				return nil, err
			}
			if !keep {
				continue
			}
			if encoded.role != currentRole {
				flush()
				currentRole = encoded.role
			}
			if encoded.toolResult {
				toolResults = append(toolResults, encoded.raw)
			} else {
				content = append(content, encoded.raw)
			}
		}
	}
	flush()
	return messages, nil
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

	// 纯单步编码，直接返回值，不感知外层缓冲或聚合状态
	// ...
	return encodedBlock{role: messageRole, raw: raw, toolResult: isToolResult}, true, nil
}
```
