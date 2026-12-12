---
id: design-system
layer: system
access: read-only
depends: []
read_when: 进入任意模块设计或开发前必读，用于确认整体分层、Go SDK 解耦边界、核心主链路与全局并发所有权红线。
---

# Praxis 系统总体架构

## 1. 分层与模块依赖图（DAG）

```text
+-------------------------------------------------------------------+
|  前端客户端：Desktop UI (frontend/src/)        [未来: Flutter App]  |
|  [工作区与项目] features/{workspace,project}                       |
|       |                        \                                   |
|       v                         v                                  |
|  [Agent与耗时] features/{agent,timing} -> [会话与Run] features/{session,run} |
|       \                        /                                   |
|        v                      v                                    |
|  [前端底座与 UI] app / api / shared / components/ui / styles        |
+-------------------------------------------------------------------+
                                  |
                                  v
+-------------------------------------------------------------------+
|  宿主适配层：backend/wails/ (Wails 3 桌面壳)   [未来: Flutter 桥接] |
+===================================================================+  <-- 唯一公开 SDK 边界 (NFR-02)
|  SDK 门面层：backend/sdk/（公开入口 / B1 校验 / 项目与会话 CRUD）    |
+-------------------------------------------------------------------+
|  纯 Go 内部实现：backend/internal/ (严禁依赖 Wails 或桌面宿主)       |
|                                                                   |
|  [应用装配]  internal/bootstrap/                                   |
|       |                                                           |
|       v                                                           |
|  [核心运行域] internal/core/session/  ->  internal/core/run/       |
|       |                                   (Coordinator/Run/Loop)  |
|       v                                                           |
|  [运行子包]  internal/core/run/{approval,toolexecution,hook}       |
|       |                                                           |
|       v                                                           |
|  [能力基础设施] modelcall / context / provider / tools / storage / |
|                 config                                            |
|       |                                                           |
|       v                                                           |
|  [内部基础工具] internal/platform/ (ID / 路径防逃逸 / 日志 / 秒表)  |
+-------------------------------------------------------------------+
                                  |
                                  v
+-------------------------------------------------------------------+
|  公开共享模型：backend/core/ (零内部依赖、零第三方依赖、纯 string ID) |
|  project / session / agent / model+timing / history / event / err |
+-------------------------------------------------------------------+
```

## 2. 依赖红线

- **SDK 宿主解耦红线**：`backend/sdk/` 是业务核心对所有宿主（当前 Wails、未来 Flutter 移动端桥接）的唯一应用入口；`backend/wails/` 只消费 `backend/sdk/` 与 `backend/core/`，严禁直接依赖 `backend/internal/**`；`backend/core/`、`backend/sdk/` 与 `backend/internal/**` 严禁引入任何 Wails 或桌面宿主依赖。
- **单向无环依赖**：上层依赖下层，严禁下层回引上层（例如 `storage`/`provider`/`tools` 只能依赖 `core` 与 `internal/platform`，绝不得反向依赖 `internal/core/{session,run}` 或 `sdk`；`core` 零内部依赖）。`backend/sdk/` 单向消费 `storage/project` 与 `internal/core/{session,run}`；`internal/core/session` 通过 3 方法最小端口 `RunCoordinator` 解耦 `internal/core/run`，`internal/core/run` 单向消费 `*session.Session`，无环无透传。
- **无教条封装与零拷贝边界**：全部资源与执行 ID 直接使用普通 `string`（生成规则封装在 `internal/platform`）；`sdk` 方法与事件直接复用 `backend/core/` 公开类型，不造只做透传的空壳 DTO 层。
- **传输与展示边界**：宿主适配层（`backend/wails/`）仅做系统原生能力（目录选择器/定位文件）、`ServiceOptions.MarshalError` 错误编码与静态注册事件投影，外部入参校验统一收口在 `backend/sdk/`（遵循 `contract-validation`），宿主不承接业务状态机，不向前端透传内部可变 Run、冻结系统提示词或原始第三方响应。
- **安全与权限边界**：子代理仅获授最小只读免审批工具，严禁进入 `run/approval` 或递归委派；前端程序分支仅依赖稳定错误码，严禁解析错误文案。
- **前端单向分层红线**：`app/` 为唯一挂载组合根，向下挂载 `features/workspace` 且禁止任何 `features/**` 反向依赖 `app/`；业务特性严格遵守 `workspace -> agent -> session -> foundation`（`api`/`shared`/`components/ui`/`styles` 零业务特性依赖，`timing/` 零 `agent/` 反向依赖），高频流增量仅在对话流组件局部订阅，严禁触发工作区外壳与侧栏重渲染。

## 3. 核心端到端主链路

- **链路 1（任务提交与流式执行）**：`Desktop UI -> wails/bindings -> backend/sdk -> internal/core/session -> internal/core/run -> core.Event -> sdk -> wails -> Desktop UI`。`internal/core/session` 确认会话处于 `open` 态后完成 Hook 改写与自动命名并交由 `run.Coordinator` 按启动不可变配置快照准入，`Run` / `Loop` 驱动多轮 ReAct（上下文、模型、审批及工具批），经 `Session` 先落盘再推 `history_appended`，结算后发布累计统计。
- **链路 2（主子代理协作与同生共死收尾）**：在 `backend/internal/core/run/` 内，`主 Run(start_subagent) -> SubagentGroup(配额与最小权限校验) -> 子 Run(独立上下文与 JSONL) -> 汇报经组回流至主 Run`；主 Run 任一路径退出都先同步取消并等待全部子 Run 收尾，再结算主 Run。
- **链路 3（会话冷打开与按需懒加载）**：`Desktop UI -> backend/sdk -> internal/core/session -> storage.OpenSession(主代理物理 RecoverTail 与首屏 + 历史子代理首尾轻量探针 + 未闭合片段扫描) -> internal/core/session(若有未闭合 Run 则计算业务统计与闭合条目并调用 AppendBatchAndSync 刷盘) -> 返回主历史首屏 + 子代理名册 + 全量累计统计`；点选历史子代理时由 `internal/core/session` 按游标懒加载正文。
- **链路 4（项目及项目内会话管理）**：`Desktop UI -> wails/bindings -> backend/sdk -> storage/project / internal/core/session`。项目注册判重、更新与级联删除直接收口在 `backend/sdk/`，删除项目时先标记 `deleting` 并置为 `archived`，再级联委托 `internal/core/session` 停运并删除该项目下全部会话，最后删除项目元数据目录。

## 4. 全局所有权与并发总则

- **会话所有者（Session Owner）**：通过显式内存生命周期状态（`opening` / `open` / `closing`）管控会话的打开、关闭、删除与提交准入，处于 `opening`/`closing` 时直接返回 `request.conflict`，杜绝关闭/删除间隙重开与同会话双主 Run 竞态；所有 I/O、模型网络请求与工具执行均在锁外运行。
- **不可变配置快照（Immutable Config）**：进程启动时由 `internal/config` 一次性只读加载并校验产出不可变 `*config.Config`，运行期间全局无锁只读共享；本地配置文件修改后重启应用生效。
- **主 Run 严格统辖子 Run（结构化并发）**：任何情况下不存在主 Run 已结束而子 Run 仍在运行的状态；无脱离主 Run 的后台子代理，无迟到报告自动唤醒新主 Run 机制。
- **单 Agent 串行落盘**：每个 Agent 日志由独立句柄互斥锁串行化追加、刷盘与读取；`run_summary` 落盘失败时正常释放执行槽并推送未确认落盘终态通知，不永久锁死会话。
- **单实例与有序退出**：桌面壳通过 Wails 3 原生 `SingleInstance` 保证单用户单实例（二次启动自动唤起已有主窗口）；退出时依次拒新请求、停运并等待全部活动会话、释放句柄、清理本次新建空会话与关闭数据库。
