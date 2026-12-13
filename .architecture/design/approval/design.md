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
  - 管理人工确认的阻塞挂起队列，提供单次有效裁决（`Resolve`）与取消自动失效机制；在进入与离开挂起等待时，通过主代理 `Run` 注入的 `OnWaitingChanged` 业务回调通知 `Run` 原子切换自身状态，并经构造期注入的 `Emitter` 配合 `Request.Source` 发射 `core.ToolApprovalRequired` / `core.ToolApprovalResolved`。
  - 在 `auto` 模式下通过主代理 `Run` 注入的非流式模型请求入口（`CompleteReview`）发起独立风险审核请求，解析并校验模型结构化判定（B5），按 `safe` 放行、`dangerous` 直接拒绝、`uncertain` 或任意审核异常保守降级为人工确认执行收口。
  - 将风险审核详情（判定、理由与异常原因）写入 `praxis.log`，并将审核请求消耗的 `Usage` 与请求次数回传上层计入当前 `RunStats`。
- **不负责**：
  - **不直接修改 Agent 运行状态**：不直接发射 `agent_state_changed`（`Run.status` 切换与 `agent_state_changed` 完全归属主代理 `Run` 在 `OnWaitingChanged` 内维护）。
  - **完全不服务子代理**（子代理仅持有只读免审批最小权限工具，不接入审批门控，无子代理审批入口）。
  - 不负责工具禁用检查、权限检查或参数格式解析（归属 `toolexecution` 与 `tools`）。
  - 不直接拼装模型重试、模型请求 Hook、模型尝试事件或 `ModelRequestError`/`ModelRequestInterrupted` 落盘（统一内聚在主代理 `Run` 注入的 `CompleteReview` 中）。
  - 不提供持久化审批规则引擎（无 `ruleId`、无“永久记住此类命令”规则库），也不向对话 JSONL 写入成功的风险审核条目。

## 2. 对外接口

### 构造与装配依赖

- `NewGate(emitter func(core.Event)) *Gate`
  - 注入依赖：跨会话共享的事件出口 `emitter`；风险审核超时（1 分钟）、输入截断上限（4 KiB）、目标理由字数（200 字符）与理由字节上限（1000 字节）均内聚为 `approval` 包内常量；风险审核详情与降级诊断直接经进程默认 `slog` 写入 `praxis.log`；装配完成后事件出口只读，跨会话并发复用。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Gate` | `ForRun(run RunContext) *RunGate` | 绑定单次主 Run 的只读上下文（`ProjectPath`、`UserInput`、`Model`、会话实时审批模式读取函数 `ApprovalMode`、非流式审核请求函数 `CompleteReview` 与状态回调 `OnWaitingChanged`），返回专属 `*RunGate` |
| `Gate` | `Resolve(ctx context.Context, decision Decision) error` | 处理前端人工批准/拒绝单次裁决（`Decision{SessionID, AgentID, RunID, CallID, Approved}`），由 `run.Coordinator` 路由调用 |
| `RunGate` | `Authorize(ctx context.Context, req Request) (Result, error)` | 按当前有效 `ApprovalMode` 执行 `bypass` / `ask` / `auto` 裁决；`Request` 含 `Source core.EventSource`、`CallID`、`ToolName`、`FrozenInput json.RawMessage`；`Result` 返回互斥裁决枚举 `Outcome`（`OutcomeApproved` / `OutcomeRiskDenied` / `OutcomeApprovalDenied`）、`ReviewUsage core.UsageTotals` 与 `ReviewAttempts int` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ApprovalMode`、`ModelConfig`、`UsageTotals`、`Event`、`EventSource`、`Error`、`RiskVerdict`）、`backend/internal/modelcall`（`Response`）、`backend/internal/provider`（`Request`、`OutputSchema`、`StopReason`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（经 `Gate.emitter` 配合 `req.Source` 发射 `core.ToolApprovalRequired` / `core.ToolApprovalResolved`）、`contract-validation`（B5 风险审核输出业务校验）。

## 4. 核心数据结构与状态不变量

- **互斥裁决枚举不变量**：`Result.Outcome` 使用显式字符串枚举（`OutcomeApproved`、`OutcomeRiskDenied`、`OutcomeApprovalDenied`），零值空串永不等于 `OutcomeApproved`，防止未裁决或异常路径零值误放行，消费方按枚举穷尽分支。
- **审批策略实时生效不变量**：每次进入 `RunGate.Authorize` 时读取当前会话有效 `ApprovalMode`（会话覆盖优先于全局默认）；策略变更立即作用于后续新操作，绝不影响已进入等待态的审批单或其他会话。
- **审批单一次性与唯一键不变量**：
  - 内存待决表按 `(RunID, CallID)` 唯一索引，每条挂起记录持有容量为 1 的结果通道与校验归属字段（`SessionID`/`AgentID`），均直接取自 `req.Source`；
  - 同一 `(RunID, CallID)` 至多被裁决一次，裁决成功或 `ctx` 取消离开时**先在锁内从映射删除并关闭/发送通道，再在锁外经 `Gate.emitter` 发射 `core.ToolApprovalResolved` 并调用 `OnWaitingChanged(false)`**；重复裁决或针对已取消/已结束任务的裁决直接返回 `generic.not_found`。
- **冻结输入防漂移不变量**：`core.ToolApprovalRequired` 与风险审核请求构造均直接消费同一份已由 `tools.Prepare` 序列化冻结的 `FrozenInput json.RawMessage`（`buildReviewRequest` 零异常构造 `provider.Request`），用户与审核模型所见即批准后实际执行内容。
- **风险审核非流式结构化输出不变量（B5）**：
  - 审核提示词与 `OutputSchema` 在 `NewGate` 时按包内常量直接初始化，明确将用户任务、工具名与参数视为不可信数据防提示注入，强制要求 JSON `{ "verdict": "safe" | "dangerous" | "uncertain", "reason": string }`，并直接通过 `CompleteReview` 走非流式请求一次取回完整响应；
  - `approval/review.go` 在 `CompleteReview` 返回后由 `parseRiskAssessment` 校验 `StopReason == completed`、严格 JSON 解码（拒绝多余字段、重复键与尾随数据）、枚举合法性及 `reason` 按包内常量上限（1000 字节）执行 UTF-8 裁剪；
  - 升级人工确认时，`aiRiskReason` 仅作界面纯文本风险提示标注，绝不参与任何程序控制分支；即便审核失败并降级人工确认，其返回的累计 `Attempts` 与 `TotalUsage` 仍一并随 `Result` 回传不漏账。

## 5. 关键流程与并发/异常边界

- **正常流程（`RunGate.Authorize`）**：
  1. 读取当前会话有效 `ApprovalMode`：
     - `bypass` -> 立即返回 `Outcome: OutcomeApproved`；
     - `ask` -> 直接进入人工确认挂起；
     - `auto` -> 构造携带 `OutputSchema` 的 `provider.Request`，调用 `CompleteReview` 执行非流式风险评估。
  2. `auto` 分支结果收口：
     - `verdict == "safe"` -> 记 `praxis.log` 并返回 `Outcome: OutcomeApproved`（附带 `ReviewUsage`/`ReviewAttempts`）；
     - `verdict == "dangerous"` -> 记 `praxis.log` 并返回 `Outcome: OutcomeRiskDenied`；
     - `verdict == "uncertain"` -> 记 `praxis.log`，携带 `riskVerdict` 与限长 `aiRiskReason` 进入人工确认挂起。
  3. 人工确认挂起：锁内登记 `(RunID, CallID)` -> 锁外调用 `OnWaitingChanged(true)` 并经 `Gate.emitter` 发射 `core.ToolApprovalRequired` -> 阻塞 `select` 等待 `Resolve` 或 `ctx.Done()` -> 离开前锁内摘除待决条目 -> 锁外发射 `core.ToolApprovalResolved` 并调用 `OnWaitingChanged(false)`；人工批准返回 `Outcome: OutcomeApproved`，人工拒绝返回 `Outcome: OutcomeApprovalDenied`。
- **并发与锁边界**：`Gate.mu` 仅保护待决映射的插入、查找与删除，**严禁持锁调用 `CompleteReview`、写日志、`OnWaitingChanged` 或发射事件**；待决项删除后即失去再次裁决资格，杜绝竞态双重执行。
- **失败与保守降级边界**：
  - 在 `auto` 模式下，若 `CompleteReview` 返回可恢复上游/超时失败、响应被截断（`StopReason != completed`）或 JSON 结构/枚举非法：**先记录完整诊断详情至 `praxis.log`，再保守降级转入人工确认（`escalate`）**，不静默放行，也不直接中断整次主 Run；
  - 若底层审核失败落盘遭遇存储错误（`execution_storage_error`）或外部 `ctx` 已取消（存储错优先于取消），立即向上返回错误，不再转入人工等待。

## 6. 代码落点

- 根路径：`backend/internal/core/run/approval/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（`auto` 审核失败默认保守降级为人工确认，而非直接放行或打断主 Run）**：假设用户选用 `auto` 是为了减少低风险打扰而非放弃安全底线，降级转人工既守住安全又不因一次审核抖动浪费整次任务进度；唯一例外是用户主动取消或底层存储故障，此时立即终止。
- **取舍 2（应用级 `Emitter` 构造注入 + `Request.Source` 显式归属 + 极简 `OnWaitingChanged` 回调）**：`Run.status` 与 `agent_state_changed` 严格归属主代理 `Run` 通过 `OnWaitingChanged(bool)` 维护，审批事件由 `Gate` 携带 `req.Source` 直发，兼顾待决表归属校验与零逐层回调透传。
- **取舍 3（彻底移除子代理审批与永久规则库）**：子代理权限已在工具层锁死为只读免审批，前端与后端均不维护复杂规则引擎和 `ruleId` 占位字段，大幅降低状态复杂度与误放行风险。
