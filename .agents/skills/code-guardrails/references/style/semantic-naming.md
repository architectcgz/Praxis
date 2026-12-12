---
stage: style
scope: universal
triggers:
  - 为新类型、函数、形参、文件命名或重构既有领域术语
  - 出现 Command/Query 等抽象架构黑话、生造系统修饰词或易误导分层边界的形参名
rule: 按真实业务语义与系统公认对称词根命名，禁用抽象模式黑话与跨层误导形参名，改名全链路收口。
---

# 精确命名、标准术语对称与全链路对齐

## 根本错因

命名是接口契约的第一道文档。工程中最常见的命名失真有三类：
1. **虚词撞词与架构黑话**：把不可变静态默认上限表叫作 `Runtime`（与真正承载活句柄/调度的运行时容器撞词），或用 `Command`/`Query` 等模式术语泛指读写与控制操作；
2. **生造修饰词替代系统公认术语**：用 `StatPlainDir` / `StatRegularFile` 这类生造且不对称的名字，隐藏了底层 `Lstat` 不跟随符号链接的关键行为；
3. **误导性形参遮蔽分层边界**：严禁依赖配置层或存储层的模块把纯值对象形参随意起名 `config` / `store`，让读者第一眼误判为越界依赖。

## 适用边界

只判断已有职责是否被准确命名。若同一入口实际混合多种读写契约，先看[操作语义](../logic/operation-semantics.md)。`Command`、`Query` 是协议或领域的真实术语时，不因词形误判；公开字段和生成符号改名先查兼容约束。

## 审查要点

- **按真实职责与业务语义命名**：
  - 业务布尔量用正向语义名（`hasLine`、`found`、`exists`）；语言惯用的查找或类型断言可保留 `ok`。同时承担读写的资源不宜仅叫 `Writer`。
  - 禁止使用 `Command` / `Query` 等抽象模式黑话泛指具体业务动作；
  - 仅保存内置默认超时、重试、水位与上限的不可变结构命名为 `Policy` / `Limits` / `Defaults`，`Runtime` 保留给真正承载运行期活句柄、协程与生命周期的对象。
- **沿用标准库与系统调用公认术语且成对对称**：涉及文件/系统原语直接沿用 `Lstat`（不跟随符号链接）、`Stat`（跟随符号链接）等既定词根（如 `LstatDir` / `LstatFile`），不生造 `Plain` / `Normal` / `Real` 等含糊修饰词。
- **形参名避开易引发跨层误解的层名**：不依赖配置/存储层的函数不把值参数命名为 `config` / `store`，按真实角色命名为 `target` / `model` / `spec` / `limits`。
- **改名全链路收口**：确认更准确术语后同批次清理旧文件名、类型前缀与残留别名，同一模块或注释中新旧术语不混用。

## 正反例对照

### 例 1：静态策略叫 `Policy`、原语对称沿用 `Lstat`、形参避开邻层名、动作直抒语义

**[BAD] 静态表叫 `Runtime`、生造不对称 `Plain`、协议层形参叫 `config`、用抽象黑话命名动作**

```go
// config/runtime.go：纯静态默认上限，与真正管理连接和调度的 bootstrap.Runtime 撞词
type Runtime struct { Model ModelRuntime; Tools ToolRuntime }

// fsutil/stat.go：掩盖了 Lstat 不解引用语义，且 Plain 与 Regular 不对称
func StatPlainDir(path string) (os.FileInfo, error)    { /* os.Lstat */ }
func StatRegularFile(path string) (os.FileInfo, error) { /* os.Lstat */ }

// protocol/encoder.go：协议层禁依赖 config，形参叫 config 引发跨层依赖错觉
func encodeMessage(config model.ModelConfig, msg model.Message) error { /* ... */ }
func ExecuteSessionCommand(ctx context.Context, id string) error      { /* 实际为停止运行 */ }
```

**[GOOD] 静态上限叫 `Policy`、对称沿用 `Lstat` 词根、形参按角色叫 `target`、动作直抒业务语义**

```go
// config/policy.go
type Policy struct { Model ModelPolicy; Tools ToolPolicy }

// fsutil/stat.go：Lstat 直接传达不跟随符号链接语义，成对简洁对称
func LstatDir(path string) (os.FileInfo, error)  { /* os.Lstat */ }
func LstatFile(path string) (os.FileInfo, error) { /* os.Lstat */ }

// protocol/encoder.go
func encodeMessage(target model.ModelConfig, msg model.Message) error { /* ... */ }
func StopRun(ctx context.Context, sessionID string) error             { /* ... */ }
```
