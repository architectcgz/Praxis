---
id: design-approval
layer: module
access: read-only
covers: [REQ-TOOL-03]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-provider, design-modelcall]
read_when: 开发或修改主代理审批策略（ask/auto/bypass）、冻结参数人工审批门控、单次裁决、OnWaitingChanged 回调或 auto 模式非流式风险审核降级逻辑时读取。
---

# 主代理分级审批与风险审核（`approval`）设计

## 1. 职责与非职责

- **负责**：
  - 仅为**主代理**需要审批的高风险工具调用执行分级审批裁决：支持全局默认与单会话覆盖两级策略（`ask` 人工逐项确认、`auto` 模型风险审核、`bypass` 跳过审批）。
  - 管理人工确认的阻塞挂起队列，提供单次有效裁决（`Resolve`）与取消自动失效机制；在进入与离开挂起等待时，通过主代理 `Run` 注入的 `OnWaitingChanged` 业务回调通知 `Run` 原子切换自身状态，并通过 `Run` 预绑定身份的 `Emit` 函数投递 `core.ToolApprovalRequired` / `core.ToolApprovalResolved`。
  - 在 `auto` 模式下通过主代理 `Run` 注入的非流式模型请求入口（`CompleteReview`）发起独立风险审核请求，解析并校验模型结构化判定（B5），按 `safe` 放行、`dangerous` 直接拒绝、`uncertain` 或任意审核异常保守降级为人工确认执行收口。
  - 将风险审核详情（判定、理由与异常原因）写入 `praxis.log`，并将审核请求消耗的 `Usage` 与请求次数回传上层计入当前 `RunStats`。
- **不负责**：
  - **构造期零全局 `Emitter` 依赖、不直接修改 Agent 运行状态**：不持有全局事件总线，不构造 `core.EventSource`，也不直接发射 `agent_state_changed`（`Run.status` 切换与 `agent_state_changed` 完全归属主代理 `Run` 在 `OnWaitingChanged` 内维护）。
  - **完全不服务子代理**（子代理仅持有只读免审批最小权限工具，不接入审批门控，无子代理审批入口）。
  - 不负责工具禁用检查、权限检查或参数格式解析（归属 `toolexecution` 与 `tools`）。
  - 不直接拼装模型重试、模型请求 Hook、模型尝试事件或 `ModelRequestError`/`ModelRequestInterrupted` 落盘（统一内聚在主代理 `Run` 注入的 `CompleteReview` 中）。
  - 不提供持久化审批规则引擎（无 `ruleId`、无“永久记住此类命令”规则库），也不向对话 JSONL 写入成功的风险审核条目。

## 2. 对外接口

### 构造与装配依赖

- `NewGate(deps Dependencies) *Gate`
  - 注入依赖：`ReviewPolicy`（`Timeout`、`MaxTextBytes`、`TargetReasonChars`、`MaxReasonBytes` 等审核常量）；风险审核详情与降级诊断直接经进程默认 `slog` 写入 `praxis.log`；构造期零 `Emitter` 依赖、无请求态可变共享配置，跨会话并发复用。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Gate` | `ForRun(run RunContext) *RunGate` | 绑定单次主 Run 的身份（`SessionID`/`AgentID`/`RunID`）、项目路径、原始用户输入、冻结模型配置、会话实时审批模式读取函数、非流式审核请求函数 `CompleteReview func(ctx context.Context, turnID string, req provider.Request) (modelcall.Response, error)`、状态回调 `OnWaitingChanged func(waiting bool)` 及预绑定身份的 `Emit func(turnID string, payload core.EventPayload)` |
| `Gate` | `Resolve(ctx context.Context, decision Decision) error` | 处理前端人工批准/拒绝单次裁决（`Decision{ SessionID, AgentID, RunID, CallID, Approved bool }`），由 `run.Coordinator` 路由调用 |
| `RunGate` | `Authorize(ctx context.Context, req Request) (Outcome, error)` | 按当前有效 `ApprovalMode` 执行 `bypass` / `ask` / `auto` 裁决；`Request` 仅含 `TurnID`、`CallID`、`ToolName`、`FrozenInput json.RawMessage`；`Outcome` 返回 `Approved`、`Denial *core.Failure`、`ReviewUsage core.UsageTotals` 与 `ReviewAttempts int` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ApprovalMode`、`ModelConfig`、`UsageTotals`、`Failure`、`Error`、`EventPayload`）、`backend/internal/modelcall`（`Response`）、`backend/internal/provider`（`Request`、`OutputSchema`、`StopReason`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（仅经 `RunContext.Emit` 投递 `core.ToolApprovalRequired` / `core.ToolApprovalResolved` 载荷值）、`contract-validation`（B5 风险审核输出业务校验）。

## 4. 核心数据结构与状态不变量

- **审批策略实时生效不变量**：每次进入 `RunGate.Authorize` 时读取当前会话有效 `ApprovalMode`（会话覆盖优先于全局默认）；策略变更立即作用于后续新操作，绝不影响已进入等待态的审批单或其他会话。
- **审批单一次性与唯一键不变量**：
  - 内存待决表按 `(RunID, CallID)` 唯一索引，每条挂起记录持有容量为 1 的结果通道与校验归属字段（`SessionID`/`AgentID`）；
  - 同一 `(RunID, CallID)` 至多被裁决一次，裁决成功或 `ctx` 取消离开时**先在锁内从映射删除并关闭/发送通道，再在锁外经 `Emit` 投递 `core.ToolApprovalResolved` 并调用 `OnWaitingChanged(false)`**；重复裁决或针对已取消/已结束任务的裁决直接返回 `generic.not_found` 或 `request.conflict`。
- **冻结输入防漂移不变量**：`core.ToolApprovalRequired` 与风险审核提示词均消费同一份 `FrozenInput json.RawMessage`（已由 `tools.Prepare` 归一化冻结），用户与审核模型所见即批准后实际执行内容。
- **风险审核非流式结构化输出不变量（B5）**：
  - 审核提示词明确将用户任务、工具名与参数视为不可信数据防提示注入，强制通过 `OutputSchema` 要求 JSON `{ "verdict": "safe" | "dangerous" | "uncertain", "reason": string }`，并直接通过 `CompleteReview` 走非流式请求一次取回完整响应；
  - `approval/review.go` 在 `CompleteReview` 返回后校验 `StopReason == completed`、严格 JSON 解码（拒绝多余字段）、枚举合法性及 `reason` 长度/UTF-8 裁剪（`MaxReasonBytes`）；
  - 升级人工确认时，`aiRiskReason` 仅作界面纯文本风险提示标注，绝不参与任何程序控制分支；即便审核失败并降级人工确认，其返回的累计 `Attempts` 与 `TotalUsage` 仍一并随 `Outcome` 回传不漏账。

## 5. 关键流程与并发/异常边界

- **正常流程（`RunGate.Authorize`）**：
  1. 读取当前会话有效 `ApprovalMode`：
     - `bypass` -> 立即返回 `Approved: true`；
     - `ask` -> 直接进入人工确认挂起；
     - `auto` -> 构造携带 `OutputSchema` 的 `provider.Request`，调用 `CompleteReview` 执行非流式风险评估。
  2. `auto` 分支结果收口：
     - `verdict == "safe"` -> 记 `praxis.log` 并返回 `Approved: true`（附带 `ReviewUsage`/`ReviewAttempts`）；
     - `verdict == "dangerous"` -> 记 `praxis.log` 并返回 `Approved: false, Denial: core.Failure{ Code: "tool_risk_denied" }`；
     - `verdict == "uncertain"` -> 记 `praxis.log`，携带 `riskVerdict` 与限长 `aiRiskReason` 进入人工确认挂起。
  3. 人工确认挂起：锁内登记 `(RunID, CallID)` -> 锁外调用 `OnWaitingChanged(true)` 并经 `Emit(turnID, core.ToolApprovalRequired{...})` 投递审批单 -> 阻塞 `select` 等待 `Resolve` 或 `ctx.Done()` -> 离开前锁内摘除待决条目 -> 锁外经 `Emit(turnID, core.ToolApprovalResolved{...})` 解除审批单并调用 `OnWaitingChanged(false)`；人工批准返回 `Approved: true`，人工拒绝返回 `Approved: false, Denial: core.Failure{ Code: "tool_approval_denied" }`。
- **并发与锁边界**：`Gate.mu` 仅保护待决映射的插入、查找与删除，**严禁持锁调用 `CompleteReview`、写日志、`OnWaitingChanged` 或 `Emit`**；待决项删除后即失去再次裁决资格，杜绝竞态双重执行。
- **失败与保守降级边界**：
  - 在 `auto` 模式下，若 `CompleteReview` 返回可恢复上游/超时失败、响应被截断（`StopReason != completed`）或 JSON 结构/枚举非法：**先记录完整诊断详情至 `praxis.log`，再保守降级转入人工确认（`escalate`）**，不静默放行，也不直接中断整次主 Run；
  - 若外部 `ctx` 已取消（用户停止主 Run 或关闭会话）或底层审核失败落盘遭遇存储错误（`execution_storage_error`），立即向上返回取消/存储错误，不再转入人工等待。

## 6. 代码落点

- 根路径：`backend/internal/core/run/approval/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`auto` 审核失败默认保守降级为人工确认，而非直接放行或打断主 Run）**：假设用户选用 `auto` 是为了减少低风险打扰而非放弃安全底线，降级转人工既守住安全又不因一次审核抖动浪费整次任务进度；唯一例外是用户主动取消或底层存储损坏，此时立即终止。
- **取舍 2（内部状态回调 `OnWaitingChanged` 与进度投递 `Emit` 分工）**：`Run.status` 与 `agent_state_changed` 严格归属主代理 `Run` 通过极简 `OnWaitingChanged(bool)` 维护，而 `ToolApprovalRequired`/`ToolApprovalResolved` 直接经 `Run` 绑定的 `Emit` 投递，既保持构造期零全局 `Emitter` 又避免多余的 Observer 转发层。
- **取舍 3（彻底移除子代理审批与永久规则库）**：子代理权限已在工具层锁死为只读免审批，前端与后端均不维护复杂规则引擎和 `ruleId` 占位字段，大幅降低状态复杂度与误放行风险。
