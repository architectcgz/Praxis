---
stage: style
scope: language-specific
triggers:
  - 编写或评审 Go（值语义与指针边界/import/字面量）、TypeScript（type import/any）或 CSS（!important）代码
  - 检查通用编码卫生（严禁 Emoji、注释语言与格式化规范）
rule: 按目标语言与仓库约定检查值语义、类型导入、格式及样式覆盖；区分语言保证与项目偏好。
---

# 语言与样式特定写法红线

## 根本错因

除跨语言通用的架构与逻辑原则外，具体语言与样式系统各自存在易引发可读性退化、编码兼容性故障、语义退化或优先级失控的写法陷阱（如代码中混入 Emoji 导致跨平台终端/脚本解析异常、Go 脱离语义滥用指针凭空引入 `nil` 判空与堆逃逸或误按值拷贝含锁结构体、长复合字面量挤在一行掩盖 diff、CSS 用 `!important` 暴力抢优先级破坏主题与无障碍降级）。

## 适用边界

只判断具体语言写法。下列格式、分组、Emoji 与样式限制属于仓库约定，跨项目使用时先核实本地规范。同步对象被复制后已导致互斥失效的，按[临界区](../logic/critical-sections.md)报告实际影响，不重复报指针风格。

## 审查要点

- **Praxis 约定**：代码和注释不使用 Emoji，状态标记使用 `[PASS]` / `[FAIL]` / `[WARN]` / `[INFO]` 等纯文本；注释与错误消息语言遵循当前仓库规范。

### Go

  - **值语义优先，明确指针使用边界**：
    - 纯数据返回值直接返回 `(T, error)`（失败返回零值 `T{}, err`），禁止只为写 `return nil, err` 而强行返回 `(*T, error)` 凭空引入 `nil` 状态；
    - 只读配置/请求入参、列表元素优先用值与值切片（`Config`、`[]Item`），避免无谓的 `*Config` 防御判空与 `[]*Item` 多余堆逃逸；
    - 表达“可能不存在”的查找优先使用 Go 惯用 `(T, bool)`（comma-ok），不靠 `*T` 返回 `nil` 混淆“未命中”与“未初始化”；
    - 仅包裹接口或底层句柄、自身无可变状态的轻量结构体（如装饰器、只读包装器）直接使用值构造与值接收者；禁止对本身已是引用语义的 `slice` / `map` / `chan` / `func` / `interface` 再套一层指针（确需原地替换切片头本身除外）；
    - **仅在以下 4 类场景使用指针 `*T`**：(1) 需要原地修改结构体状态或具有唯一实体生命周期；(2) 结构体直接持有 `sync.Mutex` / `sync.RWMutex` / `sync.WaitGroup` / `sync.Once` / `atomic.*` 等不可拷贝原语（按值拷贝会复制锁副本导致互斥失效或带锁拷贝永久死锁，须保持 `go vet` `copylocks` 零告警）；(3) 外部协议/配置 PATCH 边界确需区分“未提供”与“显式零值”，且仅限外部边界 DTO，合并进内部领域模型后立即还原为值类型；(4) 同类型已有指针接收者方法需保持方法集一致，或经实测证实热点大结构体拷贝构成瓶颈。
  - 多字段（超过 3 个字段或非简短局部值）`struct` / `map` / `slice` 复合字面量每字段独占一行；
  - `import` 按标准库 / 第三方库 / 当前模块内包分组排列；
  - 始终保持 `gofmt` 标准格式。

### TypeScript / JavaScript

  - 纯类型导入使用 `import type` 或具名 `type` 修饰，避免编译期类型与运行期值混杂；
  - 避免滥用 `any` 或无守卫的 `as` 强转掩盖类型缺口。

### CSS

  - 日常组件样式不用 `!important` 抢优先级；优先通过组件作用域、层叠顺序或 CSS 自定义属性解决。仅在目标规范明确允许时，底层 `reset` 可为不可违背的全局约束保留例外（如 `[hidden]`）。
  - `prefers-reduced-motion` 等无障碍/主题切换通过可继承 CSS token 或受控选择器实现，禁止全局通配 `* { ... !important }` 覆盖。

## 正反例对照

### 例 1（Go）：多字段复合字面量分行、import 分组与零 Emoji

**[BAD] 长结构体挤在同一行难以 diff、注释夹带 Emoji、import 混排**

```go
import (
	"myrepo/model"
	"context"
	"github.com/example/pkg"
)

// 创建任务记录（假设此处含 Emoji）
task := Task{ID: id, Owner: owner, Timeout: timeout, Retries: retries, Priority: priority}
```

**[GOOD] import 按三组清晰分隔、多字段复合字面量逐行展开、纯文本注释**

```go
import (
	"context"

	"github.com/example/pkg"

	"myrepo/model"
)

// 创建任务记录
task := Task{
	ID:       id,
	Owner:    owner,
	Timeout:  timeout,
	Retries:  retries,
	Priority: priority,
}
```

### 例 2（Go）：值语义优先，仅在原地变更、含锁实体或边界 PATCH 缺省态使用指针

**[BAD] 纯数据/只读参数/列表/查找滥用指针引入 `nil` 噪音与堆逃逸；含锁实体反倒用值接收者复制了锁副本**

```go
// 纯数据只为写 return nil, err 强行返回指针
func ParseConfig(raw []byte) (*Config, error) {
	if len(raw) == 0 {
		return nil, ErrEmpty
	}
	return &Config{TimeoutMS: 3000}, nil
}

// 只读入参、值集合与引用类型套多余指针；查找用 nil 代替 comma-ok
func ListSessions(cfg *ListConfig, allow *map[string]struct{}) ([]*SessionSummary, error)
func (r Registry) Get(name string) *Handler { return r.handlers[name] }

// 含锁结构体使用值接收者：每次调用复制出新锁，互斥失效且带锁拷贝会死锁
type Cache struct {
	mu   sync.Mutex
	data map[string]string
}

func (c Cache) Set(k, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[k] = v
}
```

**[GOOD] 纯数据、只读入参、切片与轻量包装用值；查找用 `(T, bool)`；含锁实体与外部 PATCH 边界按需用指针**

```go
func ParseConfig(raw []byte) (Config, error) {
	if len(raw) == 0 {
		return Config{}, ErrEmpty
	}
	return Config{TimeoutMS: 3000}, nil
}

func ListSessions(cfg ListConfig, allow map[string]struct{}) ([]SessionSummary, error)
func (r Registry) Get(name string) (Handler, bool) {
	h, ok := r.handlers[name]
	return h, ok
}

// 含不可拷贝锁与原地变更的唯一实体，统一用指针接收者与指针传递
type Cache struct {
	mu   sync.Mutex
	data map[string]string
}

func (c *Cache) Set(k, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[k] = v
}

// 仅在外部 PATCH 边界用指针区分“未提供”与“显式零值”，合并进内部配置后还原为值类型
type UpdateModelPatch struct {
	MaxTokens *int  `json:"maxTokens,omitempty"`
	Enabled   *bool `json:"enabled,omitempty"`
}
```

### 例 3（CSS）：用选择器层级与可继承 CSS token 替代 `!important`

**[BAD] 用 `!important` 暴力抢优先级，破坏主题覆盖与组件局部控制**

```css
.panel-btn { color: var(--danger) !important; }

@media (prefers-reduced-motion: reduce) {
    * { transition: none !important; animation: none !important; }
}
```

**[GOOD] 通过组件作用域层级与可继承 CSS 自定义属性控制状态和减弱动效**

```css
.panel-actions .panel-btn.is-danger { color: var(--danger); }

:root { --motion-fast: 150ms; }
@media (prefers-reduced-motion: reduce) {
    :root { --motion-fast: 0ms; }
}
.panel-btn { transition: color var(--motion-fast) ease; }
```
