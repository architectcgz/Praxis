---
id: design-toolexec
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-TOOL-03]
depends: [contract-error-protocol, contract-events, contract-validation, design-core, design-toolcore, design-approval]
read_when: 修改单轮工具批两阶段准备冻结、审批门控衔接、只读并行写串行调度或溢盘收口时读取。
---

# 工具批调度执行器（`toolexec`）设计

## 1. 职责与非职责

- **负责**：
  - 承接 `RunLoop` 单轮模型返回的全部工具调用列表，按确定性 4 阶段执行并产出严格按声明顺序排列的工具回执切片：
    1. **授权查找与两阶段准备（`Prepare`）**：逐项在冻结 `ToolSet` 中查验存在性并调用 `Tool.Prepare` 解析参数与冻结 `Preview`；
    2. **串行审批门控**：对标记 `RequiresApproval` 的已准备调用依次提交 `BatchRequest.Authorizer.Authorize`，避免同一轮并发弹出多张混乱审批单，并收集审批审计追踪；
    3. **只读并行、变更串行执行**：已放行的连续 `ReadOnly` 工具使用有界并发执行（默认并发上限 8），任何非只读变更工具按声明顺序严格串行执行，避免文件竞争或命令互相踩踏；
    4. **输出溢盘与进度收敛**：每个工具执行完毕后经 `toolcore.OutputSpill` 收口超长文本，发射 `EventToolState(finished)`，汇总整批 `tool_result` 块交付上层原子落盘。
- **不负责**：
  - 不持有全局工具注册表、不实现具体工具逻辑，也不直接写 JSONL 轨迹。
  - 不包含空壳扩展钩子分发层（审计追踪直接作为结构化结果返回 `RunLoop` 写入 `trace`）。

## 2. 对外接口

### 构造与装配依赖

- `NewExecutor(spill *toolcore.OutputSpill) *Executor`
  - 注入依赖：`*toolcore.OutputSpill`（超长输出自动溢盘）；分级审批门控经 `BatchRequest.Authorizer`（`Authorizer` 接口，由 `*approval.RunGate` 或 `*approval.ScheduleAuthorizer` 实现）按轮传入。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Executor` | `ExecuteBatch(ctx context.Context, req BatchRequest) (BatchResult, error)` | 按准备冻结 -> 串行审批 -> 只读有界并发/写串行 -> 溢盘流程执行整轮工具批，严格按原声明顺序返回 `BatchResult`（`Results []CallResult`、`ReviewUsage`）与取消类错误 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/toolcore`、`backend/internal/approval`、`backend/internal/platform`（`StartSpan` 计时）。
- 遵守的共享契约：`contract-error-protocol`、`contract-events`（经回调发射 `EventToolState` 与 `EventApprovalRequired`）、`contract-validation`（B5 工具授权与准备门控）。

## 4. 核心数据结构与状态不变量

- **声明序保序不变量**：即使批次中多个只读工具并行完成时间不同，`BatchResult.Results` 必须严格与模型原始 `tool_call` 声明顺序及 `callId` 一一对应，确保后续协议编码 100% 合法。
- **单工具失败不阻断合法同批兄弟（非取消类）**：参数非法、路径拒绝或单个工具执行报错仅转化为该 `callId` 的 `tool_result(ok=false, err=...)`，让模型知情调整策略；若外层 `ctx` 被 `/stop` 取消，则剩余未启动调用全部标记 `ErrExecution(canceled)` 并迅速收敛。
- **全批恒有回执不变量**：输入 N 个 `tool_call` 必然产出恰好 N 个 `tool_result`（含被拒、超时或取消项），绝不留下悬空未配对的 `tool_call`。

## 5. 关键流程与并发/异常边界

- **执行时间线**：`遍历 calls 查 ToolSet 并 Prepare -> 串行审批（若需）-> 分组调度（只读段有界并发，写调用逐个串行，启动前发射 started）-> OutputSpill 截断转存 -> 发射 completed/failed/denied -> 返回完整 BatchResult（含每项 CallResult.ApprovalResult 与 ReviewUsage）`。
- **并发与锁边界**：`Executor` 无可变实例状态；单批内并发只读协程各自写入预分配结果切片的独立下标槽位，无需互斥锁，通过 `sync.WaitGroup` 与有界信号量同步汇合。
- **失败与取消边界**：工具内部 panic 经边界 `recover` 捕获并转为 `ErrExecution(internal)` 记入诊断日志，绝不拖垮整个常驻守护进程；溢盘失败将错误记录于回执并做内存安全截断。

## 6. 代码落点

- 根路径：`backend/internal/toolexec/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（同轮审批严格串行，只读工具执行有界并行）**：聊天软件无法同时优雅操作多张并排审批卡片，串行确认保障 `/y` `/n` 零歧义；通过门控后的多个只读查询并发执行显著缩短多文件调研耗时。
- **取舍 2（移除空壳 `hook` 中间层，直接返回结构化 `TraceRecords`）**：消除零消费者的抽象分发样板，同时把审批耗时、裁决结果与工具耗时完整保留进 `v:2` JSONL 供优化分析。
