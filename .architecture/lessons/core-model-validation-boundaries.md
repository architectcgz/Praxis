---
archived: true
archived_to: [code-guardrails]
---

# 共享核心模型（`core`）：只守边界门禁，不防“内部自己写错”

## 核心区分

共享模型包中的 `Valid()` / `Validate()` 只服务于**真正穿越不可信边界的数据**（外部入参、用户可编辑配置、磁盘损坏隔离与版本门禁、外部模型输出），绝不把内部调用链或自有落盘文件当成敌对输入来做全量防御式自检。

## 典型过度校验反模式

- **给纯内部输出或展示型元数据枚举配 `Valid()`**：仅由后端常量单向产出的运行期状态、事件类型、回合/请求状态，以及不参与协议编码或状态机恢复的描述性字段（如 `StopReason`、`MessageOrigin`、`ModelRequestStage`），不需要封闭枚举校验。
- **校验内部构造与计算产物**：不落盘的内存字段（如 `Offset`）、内部秒表耗时（`Timing`）、累加统计（`UsageTotals`/`RunStats`/`AgentTotals`）、已由内部错误原语构造的 `Failure`（重复核验全码表与错误分组），属于重复检验自己代码的计算结果。
- **给内部错误参数写运行时白名单过滤**：错误对象全部由内部代码使用参数键常量构造，运行期按错误码表过滤 `params` 既拦不住往合法键塞敏感值，新增键漏改表时反而会静默丢参数，还容易在构造与读取路径上重复过滤。
- **无端防御性拷贝（`Clone`）**：对已约定发布后只读且调用方仅内联构造或只读消费的内部值（如错误 `Params`、冻结只读视图），不需要为假想的“内部调用方事后原地修改”在构造或访问路径上反复 `maps.Clone` / `slices.Clone`；仅当跨可变生命周期边界、调用方确实会继续修改原容器时才拷贝。
- **堆砌跨字段组合防呆规则**：例如“非 `assistant` 禁止带 `stopReason`”、“不同内容块类型的其余字段必须全为空”、“`completed` 不能带 `error`”、“`loadedTools` 只能挂在 `load_tools` 上”等；内部代码通过明确构造路径产生数据，不会故意拼出非法组合。
- **与边界错误码错位及无意义格式重检**：B1/B2 边界各自承担独立错误码归属（如 `invalid_request`、`configuration.invalid`），不应在 `core` 里再写一套返回 `generic.invalid_value` 的平行 `Validate()`；Go `encoding/json` 反序列化出的字符串本身已是合法 UTF-8，无需在磁盘 JSON 结构上逐字段重复调用 `utf8.ValidString`。

## 保留底线

- 保留真正驱动不可信入口校验、协议编码或恢复状态机的最小枚举校验（如审批模式、项目/会话状态、协议类型、风险审核结论、消息角色、运行终态）。
- 磁盘持久化只保留最小损坏与版本门禁（格式版本号、记录判别字段与必填载荷匹配、用户可编辑文件的基础必填与路径格式），不在反序列化层替代正常开发约束去审查内部业务逻辑。

## 正反案例对照

### 案例 1：内部错误原语移除运行时参数白名单与重复清洗

**[BAD] 在 `NewError`、`Failure()`、`ParamsOf` 多处反复执行全码表白名单过滤与拷贝**

```go
func AllowedErrorParam(code ErrorCode, key string) bool {
	switch code {
	case ErrInvalidRequest, ErrInvalidValue:
		return key == ErrParamField || key == ErrParamReason
	case ErrNotFound:
		return key == ErrParamResource
	case ErrExecutionTimeout:
		return key == ErrParamStage
	// ... 几十个错误码逐一维护
	}
	return false
}

func SanitizeErrorParams(code ErrorCode, params map[string]any) map[string]any {
	if len(params) == 0 || !code.Valid() {
		return nil
	}
	var filtered map[string]any
	for k, v := range params {
		if !validErrorParam(code, k, v) { // 还要按码表检查 int/string/枚举
			continue
		}
		if filtered == nil {
			filtered = make(map[string]any, len(params))
		}
		filtered[k] = v
	}
	return filtered
}

func NewError(code ErrorCode, params map[string]any, cause error) *Error {
	return &Error{
		Code:   code,
		Params: SanitizeErrorParams(code, params),
		Cause:  cause,
	}
}

func (e *Error) Failure() Failure {
	return Failure{
		Code:   string(e.Code),
		Params: SanitizeErrorParams(e.Code, e.Params), // 读取路径再次过滤拷贝
	}
}
```

**[GOOD] 信任内部常量构造，直接透传参数并复用标准库错误解包**

```go
func NewError(code ErrorCode, params map[string]any, cause error) *Error {
	return &Error{
		Code:   code,
		Params: params,
		Cause:  cause,
	}
}

func (e *Error) Failure() Failure {
	if e == nil {
		return Failure{}
	}
	return Failure{
		Code:   string(e.Code),
		Params: e.Params,
	}
}

func CodeOf(err error) ErrorCode {
	var target *Error
	if errors.As(err, &target) && target != nil {
		return target.Code
	}
	return ""
}

func ParamsOf(err error) map[string]any {
	var target *Error
	if errors.As(err, &target) && target != nil {
		return target.Params
	}
	return nil
}
```

### 案例 2：移除纯内部枚举、秒表耗时与累加统计的过度自检

**[BAD] 给单向产出的展示枚举和内存累加结果配全套 `Valid()` / `Validate()`**

```go
func (k EventKind) Valid() bool {
	switch k {
	case EventSessionTitleChanged, EventRunStarted, EventTextDelta /* ...20 项 */:
		return true
	default:
		return false
	}
}

func (t Timing) Validate() error {
	if t.StartedAt.IsZero() || (!t.FinishedAt.IsZero() && t.FinishedAt.Before(t.StartedAt)) {
		return NewError(ErrInvalidValue, nil, errors.New("timing is invalid"))
	}
	if t.DurationMS < 0 || t.FirstResponseMS < 0 {
		return NewError(ErrInvalidValue, nil, errors.New("timing duration cannot be negative"))
	}
	return nil
}

func (u UsageTotals) Validate() error {
	if u.InputTokens < 0 || u.InputReports > u.ReportedRequests {
		return NewError(ErrInvalidValue, nil, errors.New("usage totals invalid"))
	}
	return nil
}
```

**[GOOD] 只为真正驱动不可信入口、协议编码或恢复状态机的最小枚举保留 `Valid()`**

```go
// 保留：驱动外部入参/磁盘恢复/协议编码的闭集枚举
func (m ApprovalMode) Valid() bool {
	return m == ApprovalAsk || m == ApprovalAuto || m == ApprovalYolo
}

func (r MessageRole) Valid() bool {
	return r == MessageRoleUser || r == MessageRoleAssistant || r == MessageRoleTool
}

// 移除：EventKind / StopReason / MessageOrigin / ModelRequestStage 的 Valid()
// 移除：Timing / UsageTotals / RunStats / AgentTotals / Failure 的 Validate()
```

### 案例 3：磁盘持久化只守最小损坏门禁，移除跨字段防呆与冗余 UTF-8 检查

**[BAD] 反序列化校验里堆砌跨字段组合防呆、错误分组校验与逐字段 `utf8.ValidString`**

```go
func (b ContentBlock) Validate() error {
	switch b.Kind {
	case ContentBlockToolResult:
		if b.CallID == "" || !utf8.ValidString(b.CallID) {
			return NewError(ErrInvalidValue, nil, errors.New("invalid callId"))
		}
		if b.Name == "" || !utf8.ValidString(b.Name) || !utf8.ValidString(b.Text) {
			return NewError(ErrInvalidValue, nil, errors.New("invalid name or text"))
		}
		if b.State != nil || b.Input != "" {
			return NewError(ErrInvalidValue, nil, errors.New("disallowed fields"))
		}
		if b.Error != nil {
			if err := b.Error.Validate(); err != nil || !IsToolErrorCode(ErrorCode(b.Error.Code)) {
				return NewError(ErrInvalidValue, nil, errors.New("invalid tool error group"))
			}
		}
		if len(b.LoadedTools) > 0 && (b.Error != nil || b.Name != "load_tools") {
			return NewError(ErrInvalidValue, nil, errors.New("loadedTools only allowed on load_tools"))
		}
		if b.Timing != nil {
			if err := b.Timing.Validate(); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}
```

**[GOOD] 只检查判别字段与必填载荷键，信任 `encoding/json` 的合法 UTF-8 保证**

```go
func (b ContentBlock) Validate() error {
	switch b.Kind {
	case ContentBlockToolResult:
		if b.CallID == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.callId", ErrParamReason: "invalid"},
				errors.New("tool_result block requires callId"),
			)
		}
		if b.Name == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.name", ErrParamReason: "invalid"},
				errors.New("tool_result block requires name"),
			)
		}
		if b.Error != nil && b.Error.Code == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.error.code", ErrParamReason: "invalid"},
				errors.New("tool_result error code is required"),
			)
		}
		return nil
	}
	// ...
}
```

### 案例 4：只读发布对象不做无端防御性 `slices.Clone`

**[BAD] 在启动期一次性构建的只读目录里反复克隆切片**

```go
func NewModelCatalog(groups []ProviderCatalogGroup, entries []ModelCatalogEntry, defaultModel ModelOption) *ModelCatalog {
	defaultCopy := defaultModel
	defaultCopy.ReasoningLevels = slices.Clone(defaultModel.ReasoningLevels)
	catalog := &ModelCatalog{
		groups:       slices.Clone(groups),
		defaultModel: defaultCopy,
	}
	for _, entry := range entries {
		option := entry.Option
		option.ReasoningLevels = slices.Clone(entry.Option.ReasoningLevels)
		prepared := entry.Config
		prepared.ReasoningLevels = slices.Clone(entry.Config.ReasoningLevels)
		// ...
	}
	return catalog
}
```

**[GOOD] 约定构建后只读发布，直接持有切片零多余分配**

```go
func NewModelCatalog(groups []ProviderCatalogGroup, entries []ModelCatalogEntry, defaultModel ModelOption) *ModelCatalog {
	catalog := &ModelCatalog{
		groups:       groups,
		options:      make([]ModelOption, 0, len(entries)),
		models:       make(map[ModelChoice]ModelConfig, len(entries)),
		defaultModel: defaultModel,
	}
	for _, entry := range entries {
		config := entry.Config
		// 按默认档位与显式推理档位展开只读索引
		// ...
		catalog.options = append(catalog.options, entry.Option)
	}
	return catalog
}
```
