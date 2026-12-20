---
id: design-toolcore
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-COLLAB-03]
depends: [contract-error-protocol, contract-validation, design-core, design-platform]
read_when: 修改两阶段 Tool 协议、工具注册表、单次 Run 冻结平面 ToolSet、PathGuard 路径守卫或超长输出溢盘时读取。
---

# 工具内核原语（`toolcore`）设计

## 1. 职责与非职责

- **负责**：
  - 定义底层纯净的**两阶段 `Tool` 协议**（`Definition`、`Prepare(ctx, env, rawJSON) -> PreparedCall{Preview, Execute}`）、泛型辅助构造 `Function[Args]`、统一结果 `ToolResult`、执行环境 `Environment` 与保守安全策略标记（`ReadOnly`、`RequiresApproval`）。
  - 提供线程安全、按源分槽的 `Registry`：静态冻结 `builtins` + 互斥锁保护的动态外部源（如 `mcp:<server>` 的 `ReplaceSource` 整槽原子替换），并通过 `Snapshot(filter, mcpServers, extra...)` 产出**确定性排序的不可变平面 `ToolSet`**（顺序恒为内置工具升序 -> 绑定外部工具升序 -> `extra` 升序；无延迟发现层），另提供 `NewToolSet(tools...)` 构造独立临时快照。
  - 提供 `PathGuard` 安全路径守卫：默认阻断整个 `~/.praxis/` 数据根目录以及 `~/.ssh/**`、`~/.aws/**`、`**/.env*` 等敏感凭据路径，仅对当前 Agent 绑定的 `skillDir` 与 `<DataRoot>/tmp/tool-output/` 开放受控只读放行。
  - 提供 `OutputSpill` 超长工具输出溢盘器：超过行内阈值时自动转存至 `<DataRoot>/tmp/tool-output/`，受单次调用硬上限（默认 `10 MiB`）保护并支持按周期清理过期文件。
- **不负责**：
  - 不实现具体文件、Shell、联网、记忆、定时或 MCP 业务工具（分别归属 `design-tools`、`design-mcp`、`design-skill`）。
  - 不依赖 `storage`、`memory`、`provider`、`approval` 或 `engine`（仅导入 `core` 与 `platform`）。

## 2. 对外接口

### 构造与装配依赖

- `NewRegistry(builtins []Tool) *Registry`：装配期一次性注册不可变内置工具。
- `NewPathGuard(dataRoot string, spillDir string, allowedSkillDirs []string) *PathGuard`：每次 Run 构造冻结路径守卫。
- `NewOutputSpill(spillDir string, inlineMaxBytes int, hardDiskCapBytes int64) *OutputSpill`：默认行内阈值 16 KiB，单次磁盘硬上限 10 MiB。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Tool`（接口） | `Definition() core.ToolDefinition` | 返回工具名称、描述、JSON Schema 与来源标记 |
| `Tool`（接口） | `Policy() ToolPolicy` | 声明 `ReadOnly`、`RequiresApproval` 与并发安全属性 |
| `Tool`（接口） | `Prepare(ctx, env Environment, rawArgs string) (PreparedCall, error)` | 在 B5 边界解析并校验模型 JSON 参数，产出冻结执行预览与闭环 `Execute` 函数 |
| `toolcore` | `NewFunction[Args any](spec FunctionSpec[Args]) Tool` | 泛型包装器，统一完成 JSON 反序列化与 B5 参数校验样板 |
| `Registry` | `ReplaceSource(source string, tools []Tool)` | 原子整槽替换外部来源（如 `mcp:github`）的全部工具，不影响已冻结的活跃 Run |
| `Registry` | `Snapshot(filter core.ToolFilter, mcpServers []string, extra ...Tool) *ToolSet` | 按工具过滤规则与绑定 MCP 服务列表冻结确定性排序的不可变平面 `ToolSet`（内置升序 -> 绑定外部升序 -> `extra` 升序） |
| `toolcore` | `NewToolSet(tools ...Tool) *ToolSet` | 按名称去重并升序冻结独立工具集合，供不依赖注册表的临时运行或子调用（如 `ask_agent`）使用 |
| `ToolSet` | `Definitions() []core.ToolDefinition` | 返回排序冻结的扁平工具定义切片，直接送入 `provider.Request` 保障前缀缓存稳定 |
| `ToolSet` | `Lookup(name string) (Tool, bool)` | 在当前 Run 授权集合内 O(1) 查找工具，未命中即阻断越权调用 |
| `PathGuard` | `CheckRead(baseDir, rawPath string) (string, error)` | 校验并解析可读路径：拦截数据根目录与敏感凭据路径，放行绑定技能目录与溢盘目录只读 |
| `PathGuard` | `CheckWrite(baseDir, rawPath string) (string, error)` | 校验并解析可写路径：严禁写入整个数据根目录、绑定技能目录、溢盘目录与敏感凭据路径 |
| `OutputSpill` | `Capture(callID, raw string) (inlineText, spilledPath string, err error)` | 文本超行内上限时写入带硬上限的转存文件并返回截断预览与完整查阅路径 |
| `OutputSpill` | `SweepOlderThan(ttl time.Duration) error` | 清理过期溢盘临时文件，防止 7x24 运行磁盘无限增长 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B5 参数准备与 B6 路径守卫）。

## 4. 核心数据结构与状态不变量

- **两阶段冻结不变量**：`Prepare` 产出的 `PreparedCall{ Preview, RiskSummary, Execute }` 必须捕获全部强类型解析参数，审批展示的 `Preview` 与 `Execute` 实际执行的动作 100% 一致，防止 TOCTOU 预览欺骗。
- **平面冻结与缓存稳定不变量**：`ToolSet` 在单次 Run 启动时生成即不可变；MCP 运行中途重连或刷新只更新 `Registry` 供下一次 Run 生效，绝不在运行中途变更工具数组顺序破坏 Prompt Cache。
- **`PathGuard` 默认拒绝数据根目录不变量**：凡位于 `DataRoot`（含 `config.yaml`、`secrets.env`、`praxis.db`、`memory/`、`transcripts/`）内的路径，读写默认一律返回 `ErrPermission(path_denied)`；仅当 `CheckRead` 目标严格位于 `allowedSkillDirs` 或 `spillDir` 子树内（经符号链接实检与 `filepath.Rel` 核验）才予以放行。

## 5. 关键流程与并发/异常边界

- **正常流程**：`Registry.Snapshot（或 NewToolSet）-> provider 发送 ToolSet.Definitions() -> 模型返回 tool_call -> ToolSet.Lookup -> Tool.Prepare -> （按需审批）-> PreparedCall.Execute -> OutputSpill.Capture`。
- **并发与锁边界**：`Registry` 仅对动态外部源表持短读写锁；`ToolSet`、`PathGuard` 构造后完全只读无锁；`OutputSpill` 每次写入独占独立 `callID` 命名文件无竞争。
- **失败与取消边界**：参数非合法 JSON 或字段校验失败在 `Prepare` 返回 `ErrInvalid(invalid_args)`；越权或敏感路径在 `Prepare`/`Check*` 返回 `ErrPermission`；超硬上限磁盘写入优雅截断并在结果中显式标注截断，写盘失败归 `ErrStorage(spill_failed)`。

## 6. 代码落点

- 根路径：`backend/internal/toolcore/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（拆分纯净 `toolcore` 彻底剥离协议与实现）**：`tools`、`skill`、`mcp`、`toolexec` 全部只依赖轻量 `toolcore`，消除循环依赖并允许任意新增工具子包保持低耦合。
- **取舍 2（移除延迟工具发现层，回归平面确定性排序 `ToolSet`）**：个人助理内置工具精简且 `SKILL.md` 已承担按需工作流披露，平面冻结数组既消除协议复杂度又兼容所有中转/国产模型。
- **取舍 3（`PathGuard` 一刀切拦截整个 `~/.praxis/` 并做白名单只读豁免）**：避免遗漏 `secrets.env`、`praxis.db` 或私聊 `memory/profile.md` 被普通 `read_file` 侧路窃取，迫使记忆访问全部经由受控 `ScopedView`。
