---
id: design-tools
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-MEM-01, REQ-MEM-02, REQ-PROACT-01, REQ-COLLAB-03]
depends: [contract-error-protocol, contract-validation, design-toolcore, design-memory, design-storage, design-provider]
read_when: 修改内置文件、纯 Go 检索、宿主机终端、防 SSRF 联网抓取、作用域记忆、定时任务或同步咨询工具时读取。
---

# 内置业务工具集（`tools`）设计

## 1. 职责与非职责

- **负责**：
  - 按内聚子域提供精简稳定的内置工具集，全部实现 `toolcore.Tool` 两阶段协议并在 `Prepare` 边界完成强类型参数解析与校验：
    - `tools/fs`：`read_file`（行/字节上限与非 UTF-8 安全降级）、`write_file`（同目录临时文件原子写入）、`edit_file`（精确唯一查找替换）、`list_dir`（目录浏览）、`search_files`（纯 Go 目录遍历检索，若 `PATH` 存在 `rg` 可选加速，零随包外部二进制依赖）；
    - `tools/shell`：`shell`（自动适配宿主机原生终端，保留 Windows UTF-8 控制台编码适配、单次超时与部分输出截留）；
    - `tools/web`：`web_fetch`（代理兼容的 SSRF 防护、HTML 文本提取、字符集与二进制内容拒收、响应体大小上限）及可选可插拔 `web_search`；
    - `tools/memory`：`memory_read`、`memory_write`（支持 `append`/`overwrite`/`patch`）、`memory_search`、`memory_delete`（全部通过 `Environment.Memory` 作用域视图执行，结构性隔离私聊与群聊）；
    - `tools/schedule`：`schedule_create`、`schedule_list`、`schedule_delete`（在 `Prepare` 完成 Cron/绝对时间/延迟与时区校验，严格脱敏错误）；
    - `tools/collab`：`ask_agent`（可选轻量同步只读专项咨询，通过注入回调在内存隔离运行目标 Agent 的只读回合）。
- **不负责**：
  - 不负责 `Tool` 接口、注册表、路径守卫或溢盘底层机制（归属 `design-toolcore`）。
  - 不负责审批裁决、工具批并发调度或 `SKILL.md` / `MCP` 管理（分别归属 `design-approval`、`design-toolexec`、`design-skill`、`design-mcp`）。
  - 严禁被 `internal/provider` 导入。

## 2. 对外接口

### 构造与装配依赖

- `BuildBuiltinTools(deps Dependencies) []toolcore.Tool`
  - 注入依赖：`ScheduleStore`（定时任务仓储端口）、`HTTPTransport`（复用 `provider.NewHTTPTransport` 代理传输）、`AskAgentFunc`（可选，由 `engine` 提供的同步只读咨询回调）；记忆视图与工作目录、路径守卫在单次调用期从 `toolcore.Environment` 获取。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `tools` | `BuildBuiltinTools(deps Dependencies) []toolcore.Tool` | 装配返回全部内置工具列表供 `toolcore.NewRegistry` 一次性注册 |
| `fs` | `NewFSTools() []toolcore.Tool` | 构造 `read_file`、`write_file`、`edit_file`、`list_dir` 与纯 Go `search_files` |
| `shell` | `NewShellTool() toolcore.Tool` | 构造跨平台宿主机原生 `shell` 工具（自动处理 Windows 控制台 UTF-8 解码与超时） |
| `web` | `NewWebFetchTool(transport *http.Transport) toolcore.Tool` | 构造代理兼容的 SSRF 安全 `web_fetch` 工具 |
| `memory` | `NewMemoryTools() []toolcore.Tool` | 构造经 `Environment.Memory` 执行的 4 个作用域记忆工具 |
| `schedule` | `NewScheduleTools(store SchedulePort) []toolcore.Tool` | 构造 3 个定时任务管理工具，在 `Prepare` 完成调度参数校验 |
| `collab` | `NewAskAgentTool(fn AskAgentFunc) toolcore.Tool` | 构造同步只读咨询工具 `ask_agent(agentId, task)` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/toolcore`、`backend/internal/memory`、`backend/internal/platform`、`backend/internal/provider`（仅复用 `NewHTTPTransport`）、`backend/internal/proactive`（Cron 校验原语）。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B5 工具参数校验与 B6 路径守卫/SSRF 边界）。

## 4. 核心数据结构与状态不变量

- **安全策略默认表**：

| 工具 | `ReadOnly` | `RequiresApproval` | 路径/网络守卫 |
| --- | --- | --- | --- |
| `read_file` / `list_dir` / `search_files` | `true` | `false` | `PathGuard.CheckRead` |
| `write_file` / `edit_file` | `false` | `true` | `PathGuard.CheckWrite` |
| `shell` | `false` | `true` | 展示完整命令与 `workDir`，受本地白名单与审批保护 |
| `web_fetch` | `true` | `false` | 目标主机 + 解析 IP + 每次重定向 SSRF 检查 |
| `memory_read` / `memory_search` | `true` | `false` | `ScopedView` 强隔离 |
| `memory_write` / `memory_delete` | `false` | `false` | `ScopedView` 强隔离（群聊禁写私聊档案） |
| `schedule_create` / `schedule_list` / `schedule_delete` | 仅 `list` 为 `true` | `false` | 校验目标房间权限与无人值守策略枚举 |
| `ask_agent` | `true` | `false` | 仅允许只读免审批工具且禁止递归调用 |

- **代理兼容 SSRF 不变量（`web_fetch`）**：
  - 在 `Prepare` / 请求发出前以及**每一次** `CheckRedirect` 回调中校验目标 URL 仅限 `http`/`https`，解析其目标主机 IP 并拒绝回环（`127.0.0.0/8`、`::1`）、RFC1918 私网、链路本地（`169.254.0.0/16`、`fe80::/10`）、IPv6 ULA（`fc00::/7`）与未指定地址；
  - 仅在**直连（无代理）**模式下启用 `DialContext` 解析 IP 钉扎（防 DNS Rebinding）；当配置了本机代理（如 `127.0.0.1:7890`）时不阻断对代理地址的 TCP 连接，兼顾本地代理环境可用性与目标 URL SSRF 防护。

## 5. 关键流程与并发/异常边界

- **纯 Go `search_files` 流程**：若宿主机 `PATH` 可检出 `rg` 则走快速路径，否则自动使用纯 Go `filepath.WalkDir` + 忽略常见二进制/版本目录 + 并发限制文件扫描，绝不因缺外部二进制注册不可用工具。
- **并发与锁边界**：所有内置工具实例无可变状态，可跨多房间、多轮并行安全复用；单次调用的 `workDir`、`PathGuard`、`ScopedView` 与 `AgentID` 全部经 `toolcore.Environment` 传入。
- **失败与取消边界**：参数非法在 `Prepare` 拦截返回 `ErrInvalid`；`shell` 或 `search_files` 超时返回 `ErrExecution(timeout)` 并保留已采集的部分输出避免盲目重复执行；`schedule_*` 与 `web_fetch` 严禁将原始系统 `err.Error()` 直接暴露给模型或用户。

## 6. 代码落点

- 根路径：`backend/internal/tools/`（含 `fs/`、`shell/`、`web/`、`memory/`、`schedule/`、`collab/`，具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（精简 `edit_file` + `write_file` 文本修改原语）**：精确唯一查找替换与原子整文件写入对主流及国产大模型均具备极高成功率，实现简洁且审批预览直观清晰。
- **取舍 2（纯 Go 内置检索 + 可选 `PATH` 加速，零随包捆绑二进制）**：保持纯 Go 单文件交付体积小巧、跨架构交叉编译零额外准备脚本。
- **取舍 3（区分直连与代理传输的 SSRF 校验）**：个人电脑普遍运行本机代理，只在直连时做 `DialContext` 环回拦截而在所有模式均做目标 URL 与每跳重定向 IP 检查，消除本机代理误杀问题。
