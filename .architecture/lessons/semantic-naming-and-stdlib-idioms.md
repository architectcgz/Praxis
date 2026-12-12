---
archived: true
archived_to: [code-guardrails]
---

# 精确命名与标准术语对齐：拒绝虚词撞词、生造修饰词与误导性形参

## 核心思考方式 / 根因

命名是接口契约的第一道文档。工程里最常见的命名失真有三类：用抽象虚词给静态数据贴标签（例如把内置默认配置叫作 `Runtime`，与真正持有连接和调度器的运行时容器撞词）；用生造修饰词替代操作系统或标准库已有精确术语（例如生造 `StatPlainDir`，而不是直接用自带“不跟随符号链接”语义的 `LstatDir` / `LstatFile`）；在下游适配器里给值参数起与相邻层同名的名字（例如在协议编码器里把目标模型值参数命名为 `config`，让阅读者误以为协议层依赖了配置模块）。

这类问题不会导致编译失败，但会持续制造认知噪音：调用方必须点进源码才能确认它到底是不是活实例、到底跟不跟随符号链接、到底有没有跨层依赖。

**第一性问题**：仅凭文件名、类型名、函数名和形参名，不看实现代码，读者能否准确还原它的真实职责、底层语义与所属层次？如果标准库或操作系统已经有公认术语，是否直接沿用了它？

## 落地拆分 / 判断标准

1. **静态配置不叫 `Runtime`**：仅保存进程内置默认超时、重试、水位与资源上限的不可变结构，应直接命名为 `Policy`、`Limits` 或 `Defaults`；`Runtime` 保留给真正承载运行期活句柄、协程与生命周期的对象。
2. **优先沿用标准库与系统调用既定语义**：涉及文件或系统原语时，直接采用 `Lstat`（不跟随符号链接）、`Stat`（跟随符号链接）等公认词根，成对方法保持严格对称（如 `LstatDir` / `LstatFile`），不生造 `Plain`、`Normal`、`Real` 这类含义含糊的修饰词。
3. **形参名避开易引发架构误解的层名**：当一个层严禁依赖 `config` 或 `storage` 模块时，其函数形参不要随意起名 `config`、`store` 来指代某个纯值对象；按真实业务角色命名为 `target`、`model`、`spec` 或 `limits`。
4. **改名同步收口全链路**：确认语义更准确的名字后，同批次清理旧文件名、类型前缀与内部残留别名，避免同一包内新旧术语并存。

## 常见反模式

- **虚词撞词**：把静态常量表放进 `runtime.go` 并命名为 `config.Runtime`，而装配层又有一个真正管理数据库和调度器的 `bootstrap.Runtime`，在调用处频频产生歧义。
- **生造修饰词且命名不对称**：目录检查叫 `StatPlainDir`、文件检查叫 `StatRegularFile`，既隐藏了底层调用 `os.Lstat` 不解引用的关键行为，又破坏了成对 API 的对称性。
- **误导性形参遮蔽真实依赖**：协议编码器形参写 `func encodeBlock(config model.Config)`，调用处出现 `config.CanReplay...`，让评审者第一眼误判为协议层越界触碰了本地配置层。

## 正反案例对照

### 案例 1：静态内置策略与文件系统原语命名收口

**[BAD] 静态配置命名为 `Runtime`，目录检查生造 `Plain` 修饰词且与文件检查不对称**

```go
// config/runtime.go：全是不可变默认策略与上限，却命名为 Runtime
type Runtime struct {
	Model   ModelRuntime
	Context ContextRuntime
	Tools   ToolRuntime
}

func DefaultRuntime() Runtime { /* ... */ }

// platform/path.go：未体现 Lstat 不跟随符号链接语义，且 Plain 与 Regular 不对称
func StatPlainDir(path string) (os.FileInfo, error) { /* os.Lstat + 拒符号链接 */ }
func StatRegularFile(path string) (os.FileInfo, error) { /* os.Lstat + 拒符号链接 */ }
```

**[GOOD] 按真实职责命名为 `Policy`，文件系统原语直接沿用对称的 `LstatDir` / `LstatFile`**

```go
// config/policy.go：明确表达内置默认策略与上限，不与运行期实例撞词
type Policy struct {
	Model   ModelPolicy
	Context ContextPolicy
	Tools   ToolPolicy
}

func DefaultPolicy() Policy { /* ... */ }

// platform/path.go：Lstat 前缀直接传达不跟随符号链接语义，成对命名简洁对称
func LstatDir(path string) (os.FileInfo, error) { /* os.Lstat + 拒符号链接与目录联接 */ }
func LstatFile(path string) (os.FileInfo, error) { /* os.Lstat + 拒符号链接与非普通文件 */ }
```
