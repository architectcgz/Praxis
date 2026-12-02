# Go 错误处理规范

本文约定 Go 项目的通用错误处理准则，遵循 Go 社区的克制风格：**`Error()` 只给日志和开发者，对外采用 `{ code, params? }` 白名单映射**，保证错误分类稳定、诊断链完整且不泄露内部或第三方敏感信息。

---

## 1. 核心原则：诊断与展示分离

任何跨边界错误都必须区分三类信息，**不得互相替代**：

| 维度 | 职责 | 消费方 | 约束 |
|---|---|---|---|
| **错误码（`Code`）** | 稳定的机读分类 | 程序分支、重试策略、展示层兜底文案 | 按处理或排障差异收敛定义，不为每条文案或每层调用单独造码 |
| **受控参数（`Params`）** | 帮助终端用户定位问题的少量结构化事实 | 展示层按 `Code + Params` 模板渲染提示 | 可选字段；仅放白名单确认安全的受控值（如文件名、字段名、原因枚举、重试次数），**不写自然语言句子，也不放原始输入值或 `err.Error()`** |
| **诊断错误链（`Error()` / `Cause`）** | 完整技术上下文与根因 | 服务端日志与开发者排障 | 仅用于日志和 `errors.Is` / `errors.AsType`，**禁止默认对外透传** |

---

## 2. 领域层定义：只描述事实，不写展示文案

### 2.1 何时区分不同领域的错误

**按“调用方分支或用户排障步骤有没有差异”决定，不按包或目录机械拆分：**

- **处理方式相同 → 归入通用语义**：例如多个资源都存在“找不到”“冲突”“存储故障”，共用同一语义（如 `ErrNotFound`、`ErrConflict`、`ErrStorage`），具体实体名与 ID 只通过 `%w` 写入诊断日志。
- **处理或排障有差异 → 定义领域错误**：例如“权限不足”“资源状态冲突”“配置读取失败 vs 配置语法无效”等调用方行为或用户排障路径不同的场景。

### 2.2 哨兵错误 + 纯数据结构结构体

- **无动态排障参数** → 定义哨兵错误（`var ErrBusy = errors.New("resource busy")`）。
- **需提供动态排障信息** → 定义**纯数据结构结构体**（只存受控字段与 `Cause`，实现 `Error()` 与 `Unwrap()`，不在领域包里拼接面向用户的自然语言句子）。
- **禁止字符串裁剪**：严禁在任何边界通过 `strings.TrimSuffix` 或正则从 `err.Error()` 中反向解析错误码或提示文案。

```go
package config

import "fmt"

type Kind string

const (
	KindReadFailed Kind = "read_failed"
	KindInvalid    Kind = "invalid"
)

// LoadError 只携带受控结构化事实与底层诊断原因，不承载 UI 文案。
type LoadError struct {
	File   string // 受控配置标识（如相对文件名），而非任意拼接的诊断文本
	Kind   Kind
	Field  string // 可选：声明过的合法字段名，不填未知输入键
	Reason string // 受控原因枚举（如 "invalid_json" / "invalid_url"）
	Cause  error  // 底层原始错误，仅留诊断
}

func (e *LoadError) Error() string {
	return fmt.Sprintf("config %s (%s): %v", e.File, e.Kind, e.Cause)
}

func (e *LoadError) Unwrap() error { return e.Cause }
```

- 内部 `Error()` 遵循 Go 惯例：小写开头、无结尾标点、携带技术上下文（如 `open record %s: %w`），专供日志和排障。

---

## 3. 边界白名单映射（`{ code, params? }`）与接口克制原则

### 3.1 默认优先：边界显式白名单映射

在常规分层中，传输/展示边界可以直接依赖领域包。边界层提供统一的 `MapError(err)`，用 `errors.AsType` 与 `errors.Is` 做**显式白名单映射**，输出统一的 `WireError{Code, Params}`，**永远不直接读取 `err.Error()`**：

```go
type WireError struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

func MapError(err error) WireError {
	if cfgErr, ok := errors.AsType[*config.LoadError](err); ok {
		return mapConfigError(cfgErr)
	}
	if fieldErr, ok := errors.AsType[*validation.FieldError](err); ok {
		return WireError{
			Code: "invalid_request",
			Params: map[string]any{
				"field":  fieldErr.Field,
				"reason": fieldErr.Reason,
			},
		}
	}
	switch {
	case errors.Is(err, task.ErrBusy):
		// 不需要动态细节的错误直接省略 Params，由展示层按 Code 取兜底文案。
		return WireError{Code: "resource_busy"}
	case errors.Is(err, errs.ErrNotFound):
		return WireError{Code: "not_found"}
	case errors.Is(err, context.Canceled):
		return WireError{Code: "request_canceled"}
	case errors.Is(err, context.DeadlineExceeded):
		return WireError{Code: "request_timeout"}
	default:
		// 未在白名单中的任何错误一律安全兜底，绝不透传 err.Error()。
		return WireError{Code: "internal_error"}
	}
}

func mapConfigError(err *config.LoadError) WireError {
	params := map[string]any{
		"file": err.File,
	}
	if err.Field != "" {
		params["field"] = err.Field
	}
	if err.Reason != "" {
		params["reason"] = err.Reason
	}
	code := "config_invalid"
	if err.Kind == config.KindReadFailed {
		code = "config_read_failed"
	}
	return WireError{
		Code:   code,
		Params: params,
	}
}
```

### 3.2 `Params` 的使用约束

1. **按码显式挑字段，禁止任意透传**：`Params` 只装白名单允许的受控事实（例如配置标识、声明过的字段名、原因枚举、重试序号、数值上限等），**绝不把上游 `map[string]any`、原始用户输入值、未校验的未知键、绝对敏感路径、凭据或 `err.Error()` 塞进 `Params`**。
2. **默认省略**：绝大多数不需要动态排障细节的错误（如 `not_found`、`resource_busy`、`internal_error`）直接省略 `Params`，由展示层按 `Code` 查兜底文案。
3. **文案归展示层**：后端只产 `{ code, params? }`，展示层按模板渲染最终句子，天然解耦文案变更、避免历史记录冻结自然语言并原生支持国际化。

### 3.3 何时才引入错误接口

- **非必要不建接口**：边界层能够直接 import 领域包时，显式 `errors.Is` / `errors.AsType` 比隐式鸭子类型更直观、更不易遗漏。
- **仅在必须反转依赖时使用最小语义接口**：例如通用中间件、插件宿主或不能反向 import 领域包的跨层组件，可定义极小的分类接口（如 `interface { ErrorCode() string }`，类似标准库 `net.Error`）。
- **不鼓励把展示文案接口下沉到领域层**：避免在底层包实现 `PublicMessage() string` 这类面向 UI 的文案方法，防止展示耦合和漏实现。

---

## 4. 单一分类权与全出口防线

### 4.1 Handle Errors Once & 单一分类权

1. 一个错误在当前边界要么**完整消化并记日志**，要么**补充上下文后返回**；禁止同一层既打错误日志又继续向上返回。
2. 同语义补上下文一律使用 `fmt.Errorf("load %s: %w", id, err)`，保持原语义与错误链不变。
3. 仅在跨越新的语义边界时重新归类（保留 `%w` 原始错误链），例如：
   - 存储层记录缺失 → `ErrNotFound`；
   - 磁盘/数据库损坏数据解码失败 → 存储错误（不得误报为请求入参无效）；
   - 配置读取失败与内容/字段无效严格区分，启动与热重载保持相同分类。
4. 映射优先级必须尊重**最外层业务语义**，不得绕过外层语义直接按底层次要错误分类。

### 4.2 全出口覆盖与历史回读防线

对外边界**不只是同步接口返回值**。所有跨进程或面向外部展示的出口都必须走同一套 `{ code, params? }` 白名单映射逻辑：

1. HTTP / RPC 等同步接口返回值；
2. 异步事件流、消息队列与任务终态通知；
3. 持久化后会被展示层回读的错误字段；
4. 回调/插件执行回执与应用启动失败输出。

**严禁透传**：上游第三方响应正文、OS/SQL 原始错误、配置原文、未经确认的外部输入键、凭据/令牌、任意 `err.Error()`。

**持久化错误记录**：持久化只保存稳定错误码与受控结构化参数，不落盘自由错误文本；若需读取无法确认来源安全的历史文本字段，展示边界一律按不可信处理并走安全兜底。

---

## 5. 双错并发、取消/超时与资源清理

1. **主故障优先于取消**：当持久化提交或核心写操作失败与取消/停止同时发生时，以主故障为准；取消信号不得吞掉已发生的存储或提交错误。
2. **双错保留主分类与完整诊断链**：主错误与次要错误并存时（如“状态落盘失败 + 原业务错误”、“启动失败 + 回滚关闭失败”）：
   - 确保主错误决定最外层分类；
   - 使用 `errors.Join` 或结构化多因保留次要错误用于日志诊断；**禁止**用次要错误直接覆写主错误，也禁止静默忽略回滚/关闭错误。
3. **按真实来源区分 `context.Canceled` 与 `context.DeadlineExceeded`**：
   - 不得把上下文取消无条件改写为存储错误或外部依赖故障；
   - 明确区分主动取消、启动初始化超时、局部子操作超时与普通请求超时。
4. **收尾日志兜底**：关闭阶段若主日志器已关闭或 `Close()` 自身失败，必须回退到启动日志器或 `os.Stderr` 记录最终诊断。

---

## 6. 编码与评审自检清单

- [ ] 是否所有非日志对外出口都走 `{ code, params? }` 白名单映射，没有直接读取或透传 `err.Error()` 及第三方原始响应？
- [ ] `Params` 中是否只包含白名单受控字段，没有混入自然语言句子、原始用户输入值、未校验配置键或敏感路径？
- [ ] 领域包是否保持纯数据语义（哨兵或纯数据结构体），没有混入展示文案或通过字符串裁剪提取语义？
- [ ] 入参校验、配置加载、启动初始化、存储和外部依赖失败是否各自准确归类，没有混用通用错误码？
- [ ] 同语义补上下文是否只使用 `%w` 保留原链，而没有在中间层重复猜分类或既打日志又重抛？
- [ ] 双错并发、清理回滚与取消信号同时出现时，主故障是否既未被吞掉，也完整保留了次要错误的诊断链？
