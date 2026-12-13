---
id: design-platform
layer: module
access: read-only
covers: [REQ-WS-01, REQ-EXEC-02, REQ-TOOL-01, REQ-UI-03, NFR-03]
depends: [contract-error-protocol, contract-validation, design-core]
read_when: 开发或修改内部 ID 生成与资源名安全校验、跨平台路径规范化与符号链接防逃逸、praxis.log 结构化诊断日志或通用单调秒表 Span 时读取。
---

# 内部基础原语（`platform`）设计

## 1. 职责与非职责

- **负责**：
  - 提供全后端共用的普通 `string` ID 生成与资源名安全校验（`id.go`）：基于 UUIDv7 生成时间有序、带业务前缀的执行与资源标识，确定性派生会话主代理 ID，并通过白名单校验阻止路径穿越与 Windows 保留名。
  - 提供跨平台路径规范化与内部目录隔离原语（`path.go`）：提供跨平台路径等价键（`PathKey`）、无目录限制的跨平台路径规范化（`NormalizePath`，供工具与定位解析任意本机路径）、词法归一化防穿越（`NormalizePathInRoot`）以及面向内部数据根目录与跨会话输出目录的符号链接拒绝与子树实检（`ResolveInRoot`），产出领域无关的哨兵错误供各调用方映射为对应边界错误码。
  - 提供 `.praxis/praxis.log` 结构化运行诊断日志封装（`logging.go`）：统一承接消费边界单点故障记录（`Handle Errors Once`）与 `auto` 风险审核明细落盘，内置敏感字段脱敏、单条长度限制与按单文件体积上限轮转。
  - 提供全后端共用的单调时钟秒表原语 `Span`（`timing.go`）：统一测量模型请求、工具执行、压缩摘要与整次 Run 的首次响应与总耗时，产出只读 `*core.Timing` 快照。
- **不负责**：
  - 不对外暴露给宿主或前端（严禁被 `backend/wails` 或外部模块直接导入；仅被 `backend/sdk` 与 `backend/internal/**` 内部消费）。
  - 不感知业务状态机、业务文件类型约束（目录/普通文件判断归属各调用方）或项目注册校验（归属 `backend/sdk`），不操作 SQLite 或 JSONL 历史文件，也不提供操作系统级进程沙箱。
  - 严禁依赖任何上层业务包（仅依赖 Go 标准库、`backend/core` 与轻量 UUIDv7 实现；其中 `path.go` 仅依赖 Go 标准库）。

## 2. 对外接口

### 构造与装配依赖

- `id.go` 与 `path.go` 均为零全局状态的纯包级函数，无需构造；`path.go` 导出领域无关哨兵错误 `ErrInvalidPath`、`ErrPathOutsideRoot`、`ErrPathNotFound`、`ErrSymlinkNotAllowed`。
- `OpenLogger(path string) (*Logger, error)`（`logging.go`）：在 `bootstrap.Assemble` 首步打开已由配置层解析就绪的 `.praxis/praxis.log`，内置单文件体积上限（10 MiB）、轮转保留份数（3 份）与单条最大字节数（64 KiB）护栏，并通过 `slog.SetDefault(logger.Slog())` 注册为进程默认诊断日志器；退出时由 `bootstrap.Runtime.CloseResources` 调用 `Close()` 刷盘关闭。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `platform` | `NewProjectID() string` | 生成带 `proj_` 前缀的 UUIDv7 项目标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `NewSessionID() string` | 生成带 `sess_` 前缀的 UUIDv7 会话标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `NewSubagentID() string` | 生成带 `sub_` 前缀的 UUIDv7 子代理标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `NewRunID() string` | 生成带 `run_` 前缀的 UUIDv7 运行标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `NewTurnID() string` | 生成带 `turn_` 前缀的 UUIDv7 轮次标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `NewRequestID() string` | 生成带 `req_` 前缀的 UUIDv7 模型请求标识，全 ASCII 安全且按时间大致有序 |
| `platform` | `PrimaryAgentID(sessionID string) string` | 由合法 `sessionID` 确定性派生主代理 ID，使存储与运行层无需在 SQLite 额外持久化主代理 ID |
| `platform` | `ValidResourceID(id string) bool` | 白名单校验会被拼入磁盘路径的资源 ID：非空、限长（`<= 128` 字节）、仅允许 `[a-zA-Z0-9_-]`、拒绝 `.`/`..`/路径分隔符与大小写不敏感的 Windows 保留设备名 |
| `platform` | `IsWindowsReservedName(name string) bool` | 按大小写不敏感规则判断名称是否为 Windows 保留设备名（`CON`/`PRN`/`AUX`/`NUL`/`COM1..9`/`LPT1..9`），供资源 ID 与 Agent 目录名等跨模块安全校验复用 |
| `platform` | `PathKey(path string) string` | 生成跨平台路径等价键（Windows 下统一盘符与大小写，Unix 保留原大小写），供项目目录判重与补丁目标去重使用 |
| `platform` | `NormalizePath(baseDir, rawPath string) (string, error)` | 统一 `/` 与 `\` 跨平台路径分隔符，将相对路径锚定至 `baseDir` 并返回清理后的绝对路径（允许绝对路径与跨目录访问，拒绝控制字符与 Windows 歧义路径） |
| `platform` | `NormalizePathInRoot(root, rawPath string) (string, error)` | 在 `NormalizePath` 基础上追加词法根目录包含性检查（不访问文件系统，供内部数据目录与会话隔离边界使用） |
| `platform` | `ResolveInRoot(root, targetPath string) (string, error)` | 解析已存在目标的真实路径：对 `root` 与 `targetPath` 执行符号链接解析，拒绝符号链接并经 `filepath.Rel` 严检位于 `root` 子树内 |
| `platform` | `OpenLogger(path string) (*Logger, error)` | 打开或创建 `praxis.log`（拒绝符号链接并限制 `0o600` 权限），启用内置脱敏、截断与按体积轮转 |
| `Logger` | `Slog() *slog.Logger` | 返回底层带脱敏、截断与轮转能力的 `*slog.Logger`，供启动装配期通过 `slog.SetDefault` 注册为进程默认诊断日志器 |
| `Logger` | `Info(msg string, attrs ...any)` | 并发安全写入 INFO 级别单行 JSON 诊断日志，自动脱敏敏感键名并按体积上限轮转 |
| `Logger` | `Warn(msg string, attrs ...any)` | 并发安全写入 WARN 级别单行 JSON 诊断日志，自动脱敏敏感键名并按体积上限轮转 |
| `Logger` | `Error(msg string, attrs ...any)` | 并发安全写入 ERROR 级别单行 JSON 诊断日志，自动脱敏敏感键名并按体积上限轮转 |
| `Logger` | `Close() error` | 刷盘并关闭底层 `praxis.log` 文件句柄；关闭后写入自动安全静默丢弃不 panic |
| `platform` | `StartSpan() *Span` | 以当前 UTC 墙钟时间与单调时钟启动单协程顺序计时 `Span` |
| `Span` | `FirstResponse()` | 记录首个有效响应到达的单调耗时（毫秒），重复或结束后调用为空操作 |
| `Span` | `End() *core.Timing` | 结束计时并冻结总耗时，返回只读 `*core.Timing` 快照 |
| `Span` | `Snapshot() *core.Timing` | 返回当前计时状态的只读 `*core.Timing` 副本，不原地修改已发布指针 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`logging.go` 使用 `Error`/`ErrorCode`，`timing.go` 使用 `Timing`）、Go 标准库（`os`、`path/filepath`、`log/slog`、`time`）、`github.com/google/uuid`。
- 遵守的共享契约：`contract-error-protocol`（错误分类与脱敏）、`contract-validation`（B1 资源 ID 校验辅助与 B6 真实文件系统路径防逃逸边界）。

## 4. 核心数据结构与状态不变量

- **资源 ID 字符白名单与保留名不变量**：`ValidResourceID` 仅放行 `[a-zA-Z0-9_-]` 并调用 `IsWindowsReservedName` 拒绝 Windows 保留设备名（`CON`/`PRN`/`AUX`/`NUL`/`COM1..9`/`LPT1..9`），从根源阻断任意跨平台路径穿越与非法文件名；`IsWindowsReservedName` 同时作为跨模块复用的单一保留名判定原语。
- **反字符串前缀匹配与拒符号链接不变量（`path.go`）**：所有目录包含性判定必须基于 `filepath.Rel(realRoot, realTarget)` 检查不等于 `".."` 且不以 `".."+separator` 开头，**严禁使用 `strings.HasPrefix`**（防止 `/workspace/app` 误放行 `/workspace/app2`）；Windows 下额外校验盘符/卷名一致，拒绝跨卷与 UNC 越界访问；目标路径及根目录子树内任意中间段出现符号链接一律拒绝。
- **准备与执行分离不变量**：工具参数准备阶段通过 `NormalizePath` 将相对路径锚定至当前项目根目录并冻结为绝对路径；执行前按目标形态实检存在性与文件/目录类型。对 `.praxis` 数据根目录与跨会话私有输出目录的隔离边界仍统一走 `ResolveInRoot` 实检。
- **日志脱敏与有界体积不变量**：`Logger` 在字段属性边界强制替换疑似密钥键值为 `[REDACTED]`；字段与单条 JSON 均受内置长度上限截断，保证始终落盘合法单行 JSON；达到单文件体积上限时按内置保留份数自动轮转。
- **非空实例前置不变量（`Logger` / `Span`）**：`Logger` 仅在 `OpenLogger` 成功返回非空实例后使用，`Span` 仅由 `StartSpan` 构造且恒非空；二者全部导出方法（`Logger.Slog`/`Info`/`Warn`/`Error`/`Close` 与 `Span.FirstResponse`/`End`/`Snapshot`）均假定接收者非空，不在内部重复判空。

## 5. 关键流程与并发/异常边界

- **正常流程**：
  - 路径实检：`EvalSymlinks(root) -> 词法锚定至 realRoot -> Lstat 定位目标 -> 校验非符号链接并 EvalSymlinks -> filepath.Rel 核验位于 realRoot 内且与锚定路径等价 -> 返回安全真实路径`。
  - 日志写入：`slog.JSONHandler 经 ReplaceAttr 脱敏与字段截断编码完整一行 -> rotatingFile.Write 兜底单条超限 -> 持单锁检查文件体积按需轮转并写入`。
- **并发与锁边界**：`id.go` 与 `path.go` 零可变共享状态、完全无锁并发安全；`Span` 仅由单次操作的单协程顺序调用且快照按值副本发布，无锁竞争；`Logger` 底层 `rotatingFile` 使用单把短锁序列化写入、轮转与关闭，跨会话高并发写日志不串行乱码。
- **失败与异常边界**：
  - `path.go` 仅返回领域无关的哨兵错误（`ErrInvalidPath`、`ErrPathOutsideRoot`、`ErrPathNotFound`、`ErrSymlinkNotAllowed`）与底层 OS 错误，由各调用方按自身边界映射为 `invalid_tool_call`、`invalid_request` 或 `generic.not_found`，不向外部透出未授权路径细节；
  - `Logger` 写入发生磁盘满等 I/O 失败时静默降级至标准错误或丢弃，绝不反向中断主业务流程或引发 panic。

## 6. 代码落点

- 根路径：`backend/internal/platform/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（普通 `string` ID + 边界 `ValidResourceID`，不做强类型包装结构体）**：与 `design-core` 零拷贝原则一致，消除全仓 `.String()` 样板与序列化转换，同时在唯一 B1 入口守住路径安全。
- **取舍 2（`path.go` 只保留纯跨平台路径防逃逸原语，一律拒绝符号链接且不绑定业务错误码或文件类型）**：将项目目录注册校验归还 `sdk`、将目录/普通文件类型判断与多根目录遍历归还各调用方，既避免万能选项结构体膨胀，也让 `tools` 与 `sdk` 各自精准映射本层错误码。
- **取舍 3（诊断日志独立落盘 `praxis.log` 并内置轮转与键名脱敏）**：与对话 JSONL 物理隔离，满足 `NFR-03` 凭据保护与故障可排查性，且避免长期使用导致日志文件无限膨胀。
