---
archived: true
archived_to: [code-guardrails]
---

# 跨层共用底层原语：下沉无业务语义的物理检查，由调用方各自映射边界错误码

## 核心思考方式 / 根因

配置加载、项目存储、会话数据库、日志打开与工具安全边界都会做同一件事：用 `os.Lstat` 检查目标是否存在、拦截符号链接和平台特有目录联接（如 Windows NTFS Junction 的 `os.ModeIrregular`），并确认目标是普通目录还是普通文件。如果每个模块各自写一套私有 `inspectDir` / `checkRegularFile`，很快就会演变成多处复制粘贴且防御力度参差不齐：一处补上了 Windows 目录联接拦截，其他五处仍然漏判。

与此同时，不能为了复用就把业务错误码硬塞进底层基础包——配置层遇到符号链接要报配置无效，存储层要报存储错误或数据损坏，工具层要报非法调用。正确的拆法是把**零业务语义的物理检查**下沉到共享底层原语，通过**领域无关的哨兵错误**与标准返回值把结果交给上层，由各调用方在自己边界完成错误码映射。

**第一性问题**：同一段底层物理校验已经在多个无父子关系的模块里重复出现时，它是否可以剥离业务错误码，下沉成零外部依赖的公共原语？

## 落地拆分 / 判断标准

1. **三处同构即下沉**：凡是跨两个及以上独立领域模块（如 `config`、`storage`、`platform/logging`、`tools`）重复出现的 OS/路径/模式校验，统一沉淀到共享基础包（如 `platform`）。
2. **底层只返回领域无关哨兵错误与原始元数据**：公共原语只依赖标准库，对外返回领域无关哨兵（如 `ErrPathNotFound`、`ErrSymlinkNotAllowed`、`ErrNotDirectory`、`ErrNotRegularFile`），并用 `%w` 保留底层 `os.ErrNotExist` 等系统错误；直接返回 `os.FileInfo`，避免调用方再做一次多余系统调用取文件大小。
3. **跨平台安全细节在单点收口**：像 `mode&(os.ModeSymlink|os.ModeIrregular) != 0` 这类平台差异保护集中写在公共原语中，一次修补即可让所有上层模块同步受益。
4. **上层只做薄错误码映射**：各业务/边界模块调用公共原语后，仅按本层错误协议将哨兵错误转换为对应业务码（如 `configuration.invalid`、`storage.corrupted`、`execution.storage_error`），不再重复写 `os.Lstat` 与位掩码判断。

## 常见反模式

- **各模块各写一套 `os.Lstat` 校验**：配置层写了 `inspectPlainDir`，JSONL 层写了 `checkRegularFile`，SQLite 层写了 `checkRegularDBFileIfExists`，项目存储又写了三份重复 `Lstat`；一旦发现 Windows 目录联接绕过漏洞，极易漏改其中几处。
- **底层原语反向绑定业务错误码**：为了省去上层 `errors.Is` 映射，直接在基础路径包里返回 `configuration.invalid` 或 `storage.corrupted`，导致底层包被上层错误语义污染、无法被其他模块复用。
- **吞掉底层信息迫使调用方二次 `Stat`**：检查函数只返回 `error` 而不返回 `os.FileInfo`，导致需要顺便检查文件是否为 0 字节的调用方不得不再次访问文件系统。

## 正反案例对照

### 案例 1：将跨模块重复的 `Lstat` 校验收口为领域无关公共原语

**[BAD] 配置层与存储层各自重复手写 `os.Lstat`、符号链接检查且安全口径不一致**

```go
// internal/config/load.go
func inspectConfigDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return readConfigFailedError(path, err)
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return invalidConfigError(path, "symlink_not_allowed", err)
	}
	if !info.IsDir() {
		return invalidConfigError(path, "not_directory", err)
	}
	return nil
}

// internal/storage/project/store.go（漏掉了 Windows 的 os.ModeIrregular）
func checkProjectDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return storageError(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return corruptedError(dir)
	}
	return nil
}
```

**[GOOD] 下沉到 `platform` 提供无业务语义的 `IsLinkMode` / `LstatDir` / `LstatFile`，上层各自映射边界码**

```go
// internal/platform/path.go（仅依赖 Go 标准库，零业务错误码）
var (
	ErrPathNotFound      = errors.New("path does not exist")
	ErrSymlinkNotAllowed = errors.New("symlink is not allowed")
	ErrNotDirectory      = errors.New("path is not a directory")
	ErrNotRegularFile    = errors.New("path is not a regular file")
)

func IsLinkMode(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}

func LstatDir(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrPathNotFound, err)
		}
		return nil, err
	}
	if IsLinkMode(info.Mode()) {
		return nil, ErrSymlinkNotAllowed
	}
	if !info.IsDir() {
		return nil, ErrNotDirectory
	}
	return info, nil
}

// internal/config/load.go 与 internal/storage/project/store.go 仅调用原语并按各自边界映射错误码
func checkConfigDir(path string) error {
	_, err := platform.LstatDir(path)
	if err == nil {
		return nil
	}
	if errors.Is(err, platform.ErrSymlinkNotAllowed) {
		return invalidConfigError(path, "symlink_not_allowed", err)
	}
	if errors.Is(err, platform.ErrNotDirectory) {
		return invalidConfigError(path, "not_directory", err)
	}
	return readConfigFailedError(path, err)
}
```
