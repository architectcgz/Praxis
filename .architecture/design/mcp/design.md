---
id: design-mcp
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02]
depends: [contract-error-protocol, contract-validation, design-core, design-toolcore, design-provider]
read_when: 修改 7x24 MCP 后台监督连接、断线退避重连、list_changed 串行刷新、工具过滤或远端工具适配时读取。
---

# 弹性 7x24 MCP 管理器（`mcp`）设计

## 1. 职责与非职责

- **负责**：
  - 管理 `config.yaml` 中声明的全部外部 MCP 服务器（支持 `stdio` 与 `Streamable HTTP` 两种标准传输，HTTP 传输复用 `provider.NewHTTPTransport` 全局代理配置）。
  - 为每个已启用服务器运行独立的后台监督协程，实现**非阻塞启动**（2 秒快速就绪宽限，不因单个远端或离线服务器卡死守护进程启动）、**断线指数退避自动重连**（2s..60s + 抖动，稳定在线满 60s 后重置退避）与 `list_changed` 通知串行刷新。
  - 断线瞬间经 `toolcore.Registry.ReplaceSource("mcp:"+name, nil)` 清空失效工具槽，重连并拉取新工具清单后原子装填（应用服务器级 `allowTools`/`denyTools` glob 过滤）。
  - 将 MCP 远端工具适配为 `toolcore.Tool`，严格校验模型入参为合法 JSON 对象（空串视作 `{}`，拒绝数组/标量/`null`），并默认采用保守 `TrustReadOnly: false` 安全策略（默认需审批，仅配置显式信任时放行只读标注）。
  - 暴露实时连接状态（供 `/mcp` 指令与 `skill` 检查 `requires_mcp`）、单服务器按名手动重连与配置热重载接口。
- **不负责**：
  - 不承担延迟工具发现或按需加载（已绑定且过滤后的 MCP 工具直接进入 Agent 平面 `ToolSet`）。
  - 不直接介入运行中的审批决策或模型重试（分别归属 `design-approval`、`design-toolexec`）。

## 2. 对外接口

### 构造与装配依赖

- `NewManager(reg *toolcore.Registry, transport *http.Transport) *Manager`
  - 注入依赖：`*toolcore.Registry`（用于 `ReplaceSource` 动态刷新外部工具槽）、`*http.Transport`（复用统一网络代理传输）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Manager` | `Start(ctx context.Context, servers []ServerConfig) error` | 为每个启用服务器拉起独立监督协程，最多等待 2 秒快速就绪宽限后即返回，不阻塞守护启动 |
| `Manager` | `Status() []ServerStatus` | 返回各服务器名称、连接状态、工具数、最近错误摘要与累计重连次数（供 `/mcp` 与技能过滤消费） |
| `Manager` | `ConnectedSet() map[string]bool` | 返回当前处于 `Connected` 状态的服务器名集合，供 `skill.ResolveForAgent` 校验 `requires_mcp` |
| `Manager` | `Reconnect(name string) error` | 立即唤醒指定服务器监督协程触发重连，不存在则返回 `ErrNotFound` |
| `Manager` | `Reload(ctx context.Context, servers []ServerConfig) error` | 对比新旧配置：停止已移除或变更的服务器监督协程，启动新增或变更的服务器，保持未变服务器连接不断 |
| `Manager` | `Close(ctx context.Context) error` | 取消全部监督协程、优雅关闭 stdio 子进程与 HTTP 会话并清空全部 `mcp:*` 工具槽 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/toolcore`、`backend/internal/provider`（`NewHTTPTransport`）、官方 MCP Go SDK。
- 遵守的共享契约：`contract-error-protocol`（远端异常收口为 `ErrUpstream(mcp_error)`）、`contract-validation`（B4 远端工具清单校验与 B5 `remoteTool.Prepare` JSON 对象校验）。

## 4. 核心数据结构与状态不变量

- **单服务器状态机**：
  `Connecting -> Connected（监听 list_changed 与连接关闭） -> Disconnected（立即清槽） -> Backoff（2s..60s + 抖动；稳定满 60s 重置） -> Connecting`
- **单协程串行不变量**：每个 MCP 服务器的连接建立、`list_changed` 工具重拉、工具槽替换与断线清理全部在其专属监督协程内串行执行，彻底消除关闭与刷新之间的竞态。
- **远端工具入参不变量**：`remoteTool.Prepare` 将空字符串规范为 `{}`，严格反序列化为 `map[string]any`，若模型传入 JSON 数组、`null`、字符串或数字则立刻返回 `ErrInvalid(invalid_args)`，绝不把畸形载荷送往外部服务器。
- **保守审批不变量**：默认 `TrustReadOnly: false`（所有 MCP 工具默认 `RequiresApproval: true`），只有用户在 `config.yaml` 对特定受信任服务器显式配置 `trustReadOnly: true` 时，才尊重远端 `ReadOnlyHint` 免审批。

## 5. 关键流程与并发/异常边界

- **正常流程**：`Start` 并发拉起各服务器监督协程 -> 快速就绪的本地 stdio 服务器在 2 秒内完成握手与 `ReplaceSource` -> 运行期收到 `list_changed` 时在监督协程内重新拉取工具、应用 `allowTools`/`denyTools` glob 过滤并原子替换槽位（不影响已在进行中的 Run 冻结快照）。
- **并发与锁边界**：`Manager` 短互斥锁仅保护服务器映射与状态只读快照；实际网络握手、子进程启动与远程 `tools/call` 全程无锁执行。
- **失败与取消边界**：远端调用超时或断流返回 `ErrUpstream(mcp_error)` 且提示安全脱敏摘要，同时通知监督协程检测连接健康并进入退避重连；进程退出时 `Close` 确保所有 stdio 子进程被终止回收，无孤儿进程。

## 6. 代码落点

- 根路径：`backend/internal/mcp/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（2 秒启动宽限 + 后台监督重连）**：既保证响应快的本地 stdio 工具在守护刚就绪时即可用，又杜绝一个挂掉的远程 HTTP MCP 服务卡住整个 7x24 伴侣上线。
- **取舍 2（通过 `allowTools`/`denyTools` glob 过滤精简噪音工具，不使用协议延迟加载）**：对包含数十个接口的大型 MCP 服务由用户配置按需裁剪，保持提示词简洁且 100% 兼容中转模型。
