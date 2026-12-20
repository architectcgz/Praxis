---
id: design-platform
layer: module
access: read-only
covers: [REQ-EXEC-02, REQ-TOOL-01, NFR-01]
depends: [contract-error-protocol, contract-validation, design-core]
read_when: 修改 UUIDv7 ID 生成、安全资源名校验、跨平台路径规范化、单实例文件锁、脱敏轮转日志或单调秒表时读取。
---

# 内部基础原语（`platform`）设计

## 1. 职责与非职责

- **负责**：
  - 提供全后端共用的时间有序 UUIDv7 标识生成与安全资源名校验（阻断路径穿越与 Windows 保留设备名）。
  - 提供跨平台路径规范化与子树防逃逸原语（`NormalizePath`、`PathKey`、`IsWithinRoot`、`LstatDir`/`LstatFile`），严格使用 `filepath.Rel` 与符号链接实检，禁用 `strings.HasPrefix`。
  - 提供用户级数据目录单实例非阻塞文件锁（Unix `flock` / Windows 文件句柄独占锁）。
  - 提供 `~/.praxis/praxis.log` 结构化单行 JSON 脱敏诊断日志器（敏感键自动 `[REDACTED]`、单条截断、按体积自动轮转）与 UTF-8/符文安全截断辅助（`TruncateUTF8`、`TruncateRunes`）。
  - 提供单调时钟秒表 `Span`，统一测量模型首次响应（TTFT）、单工具耗时与整次运行耗时。
- **不负责**：
  - 不承担业务路径访问策略（如拒绝 `~/.praxis/`、放行绑定技能目录归属 `toolcore.PathGuard`）。
  - 不操作 SQLite、JSONL 轨迹或记忆文件，不依赖任何上层业务包。

## 2. 对外接口

### 构造与装配依赖

- ID、路径与保留名校验均为无状态纯函数，导出哨兵错误 `ErrInvalidPath`、`ErrPathNotFound`、`ErrSymlinkNotAllowed`、`ErrNotDirectory`、`ErrNotRegularFile`。
- `AcquireInstanceLock(lockPath string) (*InstanceLock, error)`：启动首步获取数据目录独占锁，退出末尾释放。
- `OpenLogger(logPath string) (*Logger, error)`：打开脱敏轮转日志并注册为默认 `slog.Logger`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `platform` | `NewID(prefix string) string` | 生成带前缀（如 `room_`、`run_`、`sched_`）的时间有序 UUIDv7 字符串 |
| `platform` | `ValidSlug(name string) bool` | 校验资源名/slug 非空、限长、字符白名单且非 Windows 保留名 |
| `platform` | `IsWindowsReservedName(name string) bool` | 大小写不敏感判断 `CON`/`PRN`/`AUX`/`NUL`/`COM1..9`/`LPT1..9` |
| `platform` | `PathKey(path string) string` | 生成跨平台路径等价键（Windows 统一盘符大小写，Unix 保留原大小写） |
| `platform` | `NormalizePath(baseDir, rawPath string) (string, error)` | 将相对路径锚定至 `baseDir` 并返回干净绝对路径，拒绝控制字符与歧义路径 |
| `platform` | `IsWithinRoot(root, candidate string) bool` | 用 `filepath.Rel` 按路径段与卷标核验 `candidate` 位于 `root` 子树内，禁用 `strings.HasPrefix` |
| `platform` | `TruncateUTF8(s string, maxBytes int) string` | 按最大 UTF-8 字节数安全截断字符串并附加省略号，避免切裂多字节字符 |
| `platform` | `TruncateRunes(s string, maxRunes int) string` | 按最大 Unicode 符文数安全截断字符串，超限时附加省略号 |
| `platform` | `AcquireInstanceLock(lockPath string) (*InstanceLock, error)` | 非阻塞获取用户级单实例文件锁，冲突返回 `ErrConflict(instance_locked)` |
| `InstanceLock` | `Release() error` | 解锁并关闭单实例锁文件句柄 |
| `platform` | `OpenLogger(path string) (*Logger, error)` | 打开或创建 `0600` 权限诊断日志文件，启用键名脱敏与 10 MiB / 3 份轮转 |
| `Logger` | `Slog() *slog.Logger` | 返回配置好的 `*slog.Logger` 供全局注册 |
| `Logger` | `Close() error` | 刷盘并关闭底层日志文件，关闭后重复写静默安全 |
| `platform` | `StartSpan() *Span` | 以单调时钟启动单协程计时秒表 |
| `Span` | `MarkFirstResponse()` | 记录首字响应耗时 `TTFTMs`，仅首次生效 |
| `Span` | `Finish() (latencyMs int64, ttftMs int64)` | 结束计时并返回不可变总耗时与首字耗时（毫秒） |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、Go 标准库、`github.com/google/uuid`。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B6 文件系统防逃逸底层原语）。

## 4. 核心数据结构与状态不变量

- **严格子树包含不变量**：目录边界核验只允许通过 `filepath.Rel(realRoot, realTarget)` 检查不等于 `".."` 且不以 `".."+sep` 开头，Windows 额外核对卷标一致，杜绝前缀碰撞绕过。
- **日志脱敏不变量**：任何包含 `key`/`secret`/`token`/`password`/`authorization` 的日志属性键一律在输出前替换为 `[REDACTED]`，单行限长 64 KiB。
- **单实例不变量**：同一数据目录同一时刻至多一个常驻进程持有锁，进程崩溃退出后由操作系统内核自动回收文件锁。

## 5. 关键流程与并发/异常边界

- **正常流程**：`AcquireInstanceLock` -> `OpenLogger` -> 运行期各模块调用纯路径/ID/秒表原语 -> 退出逆序 `Logger.Close()` -> `InstanceLock.Release()`。
- **并发与锁边界**：ID、路径函数零状态完全并发安全；`Span` 限单协程顺序使用无锁；`Logger` 内部单互斥锁保护写入与轮转切分。
- **失败与取消边界**：`Logger` 遇磁盘满静默降级至 stderr，绝不阻断或 panic 主业务；路径原语仅返回哨兵错误交由上层按边界归类。

## 6. 代码落点

- 根路径：`backend/internal/platform/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（纯文件锁实现跨平台单实例，无 CGO、无 PID 文件竞态）**：Unix 与 Windows 通过条件编译文件分别使用内核文件锁，进程异常崩溃时 OS 自动释放，避免遗留死 PID 文件阻断重启。
- **取舍 2（通用 `NewID(prefix)` 与精简 `Span` 返回值）**：消除多余的逐实体 ID 构造样板与计时指针分配，保持基础原语简洁稳定。
