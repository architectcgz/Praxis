---
stage: architecture
scope: 多个模块共享相同的操作系统或文件系统检查语义
triggers:
  - 多个独立模块出现重复的底层 OS、路径防逃逸、符号链接或文件类型物理检查
  - 底层公共原语直接耦合某个上层业务模块的专用错误码或配置类型
rule: 重复的跨平台底层物理检查下沉为单一无业务语义原语，向外暴露哨兵错由上层按各自域映射。
---

# 跨层底层物理原语下沉与错误解耦

## 根本错因

多个无父子关系的模块（配置加载、持久化存储、日志系统、工具执行）往往重复执行相同的底层物理检查（不跟随符号链接检查、拦截跨平台目录联接、校验普通文件/目录）。若各模块各自复制粘贴私有检查函数，很快会出现跨平台安全口径分裂（一处拦截了特殊联接类型，其他几处漏判）；反过来若为了复用把业务错误码硬塞进底层基础包，又会污染底层导致其他领域无法复用。

## 适用边界

只判断可复用的底层能力及其依赖方向。查询路径元信息与保证随后打开的对象安全不是同一操作，不能因代码相似就合并。上层放置安全检查的位置由[校验归属](./validation-boundaries.md)判断。

## 审查要点

- **对照语义再复用**：核对是否跟随链接、检查的对象、错误语义和平台要求；真正相同且需要共同演进时才下沉，不按出现次数强制抽包。
- **单点收口跨平台安全细节**：平台差异保护（如同时拦截符号链接与 Windows NTFS 目录联接）集中在底层原语实现，一次修补全仓受益。
- **底层只返领域无关哨兵错误与原始元数据**：公共原语只依赖语言标准库，包装保留系统底层错误并直接返回已读取的元数据（如文件信息，避免调用方二次系统调用），严禁反向绑定业务错误码。
- **上层只做薄错误码映射**：各上层边界调用原语后，仅按本层错误协议将哨兵错误转换为对应业务错误码。

## 正反例对照

### 例 1：同构底层路径安全检查下沉无业务语义原语，上层各自映射边界错误码

**[BAD] 两个业务模块各自重复手写 `Lstat` 检查，其中一处漏掉跨平台目录联接拦截**

```go
// config/load.go（拦截了符号链接与 Windows 目录联接）
func inspectConfigDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil { return readConfigErr(path, err) }
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() {
		return invalidConfigErr(path, err)
	}
	return nil
}

// storage/store.go（复制时漏掉 os.ModeIrregular，跨平台安全口径分裂）
func checkStoreDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil { return storageErr(err) }
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return corruptedErr(dir)
	}
	return nil
}
```

**[GOOD] 下沉无业务语义的基础原语单点收口跨平台防护并返回哨兵与元数据，上层薄映射**

```go
// fsutil/stat.go（仅依赖标准库，零业务错误码）
var (
	ErrPathNotFound      = errors.New("path does not exist")
	ErrSymlinkNotAllowed = errors.New("symlink is not allowed")
	ErrNotDirectory      = errors.New("path is not a directory")
	ErrNotRegularFile    = errors.New("path is not a regular file")
)

func IsLinkMode(mode os.FileMode) bool { return mode&(os.ModeSymlink|os.ModeIrregular) != 0 }

func LstatDir(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrPathNotFound, err)
		}
		return nil, err
	}
	if IsLinkMode(info.Mode()) { return nil, ErrSymlinkNotAllowed }
	if !info.IsDir() { return nil, ErrNotDirectory }
	return info, nil
}

// 上层 config/storage 仅按各自边界映射错误码，且可直接复用返回的 FileInfo
func checkConfigDir(path string) error {
	_, err := fsutil.LstatDir(path)
	if err == nil { return nil }
	if errors.Is(err, fsutil.ErrSymlinkNotAllowed) || errors.Is(err, fsutil.ErrNotDirectory) {
		return invalidConfigErr(path, err)
	}
	return readConfigErr(path, err)
}
```
