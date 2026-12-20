---
id: design-approval
layer: module
access: read-only
covers: [REQ-TOOL-03, REQ-CHAN-03, REQ-PROACT-01]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-config, design-platform]
read_when: 修改本地安全白名单、5 分钟超时审批门控、提示发出屏障、显式 /y /n 裁决、auto 风险审核或无人值守定时审批策略时读取。
---

# 分级审批与风险把关（`approval`）设计

## 1. 职责与非职责

- **负责**：
  - 提供全系统统一的授权决策入口 `Gate`：依次执行**本地安全白名单匹配** -> **交互模式分支（`ask` / `auto` / `bypass`）**或**无人值守定时任务策略（`readonly` / `allowlist` / `bypass`）**。
  - 维护待人工审批表（按 `(roomID, approvalID)` 索引，短码如 `a3`），强制实施**提示已发送顺序屏障**（仅接受聊天渠道在提示成功送达之后收到的主人 `/y` / `/n`）与**强制等待超时**（默认 5 分钟自动拒绝并通知，彻底防死锁）。
  - 实现 `auto` 模式专用风险审核器：支持配置低成本专用 `reviewModel`（未指定时回退当前模型），非流式结构化输出 `{verdict: allow|deny|uncertain, reason}`（最多重试 2 次），`allow` 自动放行、`deny` 直接拦截、`uncertain` 或审核失败平滑升级人工确认并附带风险说明。
- **不负责**：
  - 不解析聊天文本中的 `@` 前缀或斜杠词法（由 `daemon` 在 B1 入口解析并验证主人身份后调用 `Resolve`）。
  - 不执行工具本身或管理工具并发批（归属 `design-toolexec`）。

## 2. 对外接口

### 构造与装配依赖

- `NewGate() *Gate`：构造全进程跨房间共享的待决审批表门控实例。
- `NewScheduleAuthorizer(policy core.ScheduleApprovalPolicy, allowlist []string) *ScheduleAuthorizer`：为无人值守定时任务与只读子查询构造非交互式审批策略器。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Gate` | `ForRun(run RunContext) *RunGate` | 绑定单次运行上下文（审批配置、房间模式覆写、审核模型与 `ReviewFunc`、事件回调）生成运行期审批门控 |
| `Gate` | `MarkPromptDelivered(roomID, agentID, callID string) bool` | 渠道成功发出审批提示后解锁对应待决项的顺序屏障，防止此前消息误触发审批 |
| `Gate` | `Resolve(decision Decision) error` | 供 `daemon` 快路径提交主人的显式 `/y` / `/n` 裁决（按 `RoomID` 与可选 `ShortID` 匹配待决项） |
| `Gate` | `FirstPendingForRoom(roomID string) *core.PendingApproval` | 返回当前房间最早创建的待确认审批项副本供 `/status` 查询，无挂起项时返回 `nil` |
| `RunGate` | `Authorize(ctx context.Context, req Request) (Result, error)` | 执行完整授权流程（白名单 -> 策略分支 -> 风险审核或等待人工裁决），返回放行/拒绝结果及 `trace` 审计数据 |
| `ScheduleAuthorizer` | `Authorize(ctx context.Context, req Request) (Result, error)` | 按无人值守策略（`readonly` / `allowlist` / `bypass`）即时裁决，绝不进入人工等待 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/config`、`backend/internal/platform`（`auto` 风险审核通过 `RunContext.Review` 回调注入，不直接依赖 `modelcall`）。
- 遵守的共享契约：`contract-error-protocol`（拒绝归 `ErrPermission(approval_denied | risk_denied)`，超时归 `ErrExecution(approval_timeout)`）、`contract-events`（经回调发射 `EventApprovalRequired`）、`contract-validation`（B5 风险审核 JSON 校验）。

## 4. 核心数据结构与状态不变量

- **本地白名单优先不变量**：每次进入需审批工具前，先检查本地配置白名单（受信任工具名与 `shell` 安全只读命令前缀，如 `git status`、`go vet`）；命中则直接放行并记 `trace(event="approval", decision="allowlist")`，不打扰主人。
- **提示屏障与单次裁决不变量**：
  - 待审批项创建时 `delivered == false`；在 `MarkPromptDelivered` 解锁之前到达的任何裁决均视为预发消息直接忽略/拒绝；
  - 每个待审批项在短锁内原子转移至终态，确保至多一次有效裁决，重复 `/y` 或任务取消后的迟到 `/y` 一律返回 `ErrConflict(approval_resolved)`。
- **无人值守零挂起不变量**：定时任务与只读子查询使用 `ScheduleAuthorizer`，绝不进入人工等待分支：`readonly` 拒绝全部需审批工具、`allowlist` 仅放行白名单、`bypass` 直接放行。
- **强制超时不变量**：人工等待必然绑定 `timeout` 定时器（默认 5 分钟），到期自动清理待决项并返回 `OutcomeTimedOut`。

## 5. 关键流程与并发/异常边界

- **交互人工确认流程**：
  1. `RunGate.Authorize` 生成短码 `ShortID` 登记入待决表并回调上层发射 `EventApprovalRequired`；
  2. `daemon` 向通道发送冻结预览（提示主人显式发送 `/y` 放行或 `/n` 拒绝，群聊中仅认可人类主人裁决，忽略任何同伴机器人消息），发送成功后立即调用 `MarkPromptDelivered`；
  3. 阻塞等待 `decision` 通道、`timeoutTimer` 或 `ctx.Done()` 三选一；
  4. 收到人类主人 `/y` 调用 `Resolve(Decision)` 即唤醒放行，超 5 分钟则自动拒绝并由 `toolexec` 将超时原因回传模型与通知用户。
- **并发与锁边界**：`Gate` 单互斥锁仅保护内存待决映射，绝不持锁发起 `ReviewFunc` 网络调用或等待人工响应通道。
- **失败与取消边界**：`auto` 审核最多重试 2 次，格式非法或请求失败绝不静默放行，而是降级升级为人工确认并附带原因说明；Run `ctx` 取消（如 `/stop`）时立即清理条目并唤醒等待协程。

## 6. 代码落点

- 根路径：`backend/internal/approval/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（仅接受显式 `/y` `/n` + 提示发出屏障）**：拒绝模糊自然语言口语匹配，从根源避免用户在群聊或连发私聊时无意间放行高危操作。
- **取舍 2（5 分钟强制超时自动拒绝）**：确保主人临时离开手机时，私聊与群聊房间不会无限期卡在等待审批状态。
- **取舍 3（支持低成本专用 `reviewModel`）**：让高价推理主模型专注主任务，把高频风险初筛交给快速便宜模型，兼顾响应速度与成本。
