---
id: design-naming
layer: module
access: read-only
covers: [REQ-WS-02, REQ-MODEL-01]
depends: [contract-events, contract-error-protocol, contract-validation, design-hook, design-storage, design-modelcall, design-config]
read_when: 首条消息普通命名、首轮成功后的独立智能标题及后台任务收尾时读取。
---

# 会话自动命名（`naming`）设计

## 1. 职责与非职责

- 以两个内置观察 Hook 实现首条消息即时命名与可选智能优化。手动改名由 SDK 处理，三条路径共用 SQLite 标题条件更新与同一种标题事件。
- 不持有 Session、Run、历史文件或主任务槽位，不改变输入、执行结果或主任务统计。

## 2. 对外接口

### 构造与装配依赖

- 由 bootstrap 注入最小函数依赖（标题条件更新函数 `UpdateTitle`、单次非流式模型调用函数 `Complete`）、可选的独立标题模型配置、事件出口和应用管理的后台上下文，不直接依赖 `sqlite.Database` 或完整 `modelcall.Client` 接口。作为同一实例注册到 Hook Dispatcher。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `naming` | `New(deps Dependencies) *Service` | 创建命名组件并建立独立的任务所有权 |
| `Service` | `AfterUserInput(ctx, input hook.UserInput) error` | 首条用户消息已刷盘，同步尝试写入普通标题 |
| `Service` | `AfterRun(ctx, result hook.RunResult) error` | 消费本轮命名资格，符合全部条件时登记异步任务并立即返回 |
| `Service` | `Shutdown(ctx) error` | 关闭派发、取消并等待已接纳的命名工作，遵守应用剩余退出预算 |

## 3. 依赖契约

- 仅依赖 `core`、`run/hook`、`modelcall`（响应类型）与 `provider`（请求与停止原因类型），通过注入的最小函数消费标题条件更新与单次模型调用能力，遵循 `design-hook`、`design-config`、`design-modelcall`、`design-storage`、`contract-events`、`contract-error-protocol` 与 `contract-validation`。

## 4. 核心数据结构与状态不变量

- 只有第一次主任务的原始用户输入参与普通命名。规范化空白，按 Unicode 字符截取至 40 个字符；不改变历史正文。
- 标题所有权只用条件写入判断。首次条件为 `title = ''`。仅写入成功且配置标题模型时，在 Naming 内按 RunID 暂存本次生成的标题，供本轮结束消费。并发会话独立，锁内只交接值，不做 I/O。
- 运行结束无论成功、失败、中断或结算未提交均取走该轮暂存值；没有资格的回调直接返回。进程重启、历史恢复不补发命名任务。

## 5. 关键流程与并发/异常边界

### 普通标题

1. `AfterUserInput` 仅观察已持久化的主代理用户消息。按首条事实标记筛选，不以空标题推断首轮。用户先命名时条件写不命中，普通和智能命名均放弃。
2. 写成功即发布 `session_title_changed`，使用同次写入的标题与时间。预期冲突不重试；其他错误由观察者边界一次记录，主任务继续。

### 智能标题

1. 必须同时满足：主代理、普通标题写入成功、首次结算已提交且累计 `Runs == 1`、本次 `completed`、有有效最终回复、已明确指定独立标题模型。首次失败、中断或无回复均不在后续轮次补做。
2. 后台只复制项目、会话、原标题和首问、最终答复等必要值。使用独立限时上下文与命名提示词，单次非流式调用；对话素材仅限首问与主代理最终答复，不传执行系统指令、工具、思考或中间记录。不开工具，不写对话历史，不产生主任务模型事件，不触发递归 Hook。
3. 空白、非法或不可用结果保留普通标题。写入要求标题仍等于本轮普通标题；人工改成其他标题、会话已删除时直接放弃。成功才向项目目录和仍在的页签推送更新。
4. 没有模型配置不发请求；调用失败只记脱敏诊断，无重试、无主模型兜底。普通关页与下次提交不取消命名。先登记工作再启动 goroutine，退出取消并等完成后才能关库和事件出口。

## 6. 代码落点

- 根路径：`backend/internal/core/naming/`。文件清单与职责见 `.architecture/directory.md`。

## 7. 关键取舍（前提与边界）

- 普通标题同步写入，保证回调次序；模型调用不阻塞下一轮。主任务终态不受任一命名失败影响。
- 标题比较不区分同值重写及改回同值；不额外记录标题来源。只有显式配置时才向标题模型发送两段正文。
