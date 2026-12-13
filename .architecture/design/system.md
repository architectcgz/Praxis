---
id: design-system
layer: system
access: read-only
depends: []
read_when: 进入模块设计或开发前，确认系统分层、应用入口、主链路、运行实体所有权及退出顺序。
---

# Praxis 系统总体架构

## 1. 分层与模块依赖图

箭头表示调用方依赖被调用方。运行时传给会话的项目引用和停运回调，不产生反向包依赖。

```text
frontend/src/app -> features/workspace + project
                 -> features/agent + timing -> features/session + run
                 -> api / shared / components/ui / styles
                          |
                    Wails 生成绑定
                          |
backend/wails -> backend/sdk -> internal/bootstrap（装配）
                       |
                       +-> internal/core/project -> internal/core/session -> storage/history
                       +-> internal/core/run ------> internal/core/session
                       |        +-> run/{approval,toolexecution,hook}
                       |        +-> config / context / modelcall / tools
                       +-> internal/core/naming -> run/hook + modelcall
                       +-> internal/storage/{sqlite,history}

底层能力：provider / tools / config / internal/platform
公开共享模型：backend/core（仅标准库）
```

## 2. 依赖与数据边界

- `backend/sdk` 是所有宿主的唯一业务入口。Wails 层只依赖 SDK 和公开 `core`，负责桌面系统能力、绑定错误编码与静态事件投影。SDK、公开模型和 `internal` 不引入宿主依赖。
- `bootstrap` 按依赖顺序装配。SDK 负责应用准入、按项目协调、元数据操作和跨模块编排。`project` 和 `run` 单向依赖 `session`。Session 只声明读取项目身份与路径的最小接口，不依赖具体 Project 或 Coordinator；Naming 仅通过注入的最小函数消费标题条件更新与单次模型调用，不直接依赖 `storage/sqlite`。
- `storage/sqlite` 和 `storage/history` 互不依赖。数据库 `~/.praxis/praxis.db` 是项目和会话元数据来源；每个 Agent 的日志是历史与已确认累计的来源。数据损坏不自动重建，已有不兼容格式不导入或清除。
- ID 使用普通 `string`。具体会话请求显式传入项目和会话 ID，SDK 在 B1 一次校验外部格式，按两级坐标核对归属。状态所有者负责动态准入。跨层共享值不得暴露内部可变实体、密钥、系统提示或私有续传数据。
- 子代理只获得最小只读免审批工具，不走主审批门或递归委派。工具调用按冻结参数执行。前端只按稳定错误码分支，遵循 `contract-error-protocol`、`contract-validation`、`contract-events` 和 `contract-history-jsonl`。
- 前端 `app` 挂载 TanStack Query v5，Query Cache 统一持有服务端状态。目录和页签分键；会话快照按项目与会话隔离，历史与实时输出再按 Agent 隔离。React 管草稿、模型选择与视图，业务 Hook 管提交和关闭协调。基础层不依赖业务特性，`timing` 不反向依赖 `agent`。

## 3. 端到端主链路

1. **目录与打开**：SDK 分页查库，创建会话只写元数据。首次显式打开时按需装载 Project，注册 `opening` 实例。History 处理物理尾部、主首屏和子代理探针；Session 同步补齐未闭合运行，再发布打开快照。历史分页仅访问已打开会话。重复点击激活保活页签，不重复打开。
2. **提交与执行**：SDK 取得会话短操作资格，Coordinator 确认运行条件并独占主槽，返回 RunID。异步只读检查通过后同步提交原文，先发用户消息，再发 `run_started`，依次调用 `AfterUserInput`、`BeforeRun`，构建上下文并驱动 Loop。未能提交仅发 `run_not_started`，草稿保留。
3. **主子结算**：主 Run 通过 `SubagentGroup` 管理子任务、最小授权和报告。先停子并等待，再刷盘主汇总；发 `run_ended` 或 `run_exited_uncommitted`，同步执行 `AfterRun` 后释放槽位。独占覆盖整个提交、执行和收尾。
4. **命名与投影**：Naming 以两项内置 Hook 同步写首问标题，满足条件才在应用托管的后台优化。手动和自动改名共用条件写与标题事件。桌面单通道按会话分派，目录独立接收标题，不依赖打开页签。
5. **关闭与删除**：先关门、排空、停运、关句柄。关闭只注销，删除在占位下先清历史再删元数据。归档、删除项目要求没有注册会话；项目删除先归档再尽力清理关联会话，全成功才删项目，不触碰代码目录。归档允许只读打开，重新启用即时生效。

## 4. 全局所有权与并发总则

| 所有者 | 持有及保护范围 | 结束条件 |
| --- | --- | --- |
| `sdk.App` | 应用准入、Project 注册表、项目级操作资格、本次创建集合、外部调用和独立清理任务 | 应用退出 |
| `Project` | 固定身份与路径、共享启用状态、本项目 Session 注册表 | 项目删除或应用退出 |
| `Session` | 打开与排空、审批覆盖、主子名册、日志资源和已结算摘要 | 显式关闭、删除或应用退出 |
| `Coordinator` | 每会话主任务槽、任务取消和停运；主 Run 拥有子任务组 | 未启动终态或主子结算与观察完成 |
| `Naming` | 本轮普通命名结果及独立限时的智能命名任务 | 结果消费、任务完成或退出排空 |

- 启动配置冻结共享。应用、项目、会话和任务各自短锁只保护内存切换，不持有这些锁做 I/O、调 Hook、调外部组件、发事件或等待。每个 Agent 文件独立串行化读写与关闭。
- 会话生命周期为 `opening/open/closing/deleting`，区别于持久状态。先登记再使用，按原实例注销；不得以状态预读代替登记。切换页签不关闭，无按时间或容量淘汰。
- RPC 取消不撤销已接纳的关闭或删除，不控制已交付的主任务。用户停止按 RunID 精确路由。输入与终态写入使用独立限时上下文，不能假定文件系统调用可被强制打断。
- Wails 原生 `SingleInstance` 保证单用户单实例。SDK 在共享 30 秒预算内关外部准入、停运主子任务、排空已接纳请求及独立操作、取消并回收命名、遍历项目关闭会话、按条件清理本次新建空会话，最后关闭数据库并释放订阅等资源。超时记录阶段并返回错误，由宿主决定终止，不强关仍被使用的资源。
