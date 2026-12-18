---
id: design-proactive
layer: module
access: read-only
covers: [REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-error-protocol, contract-validation]
read_when: 开发或修改定时任务调度器、5 段 Cron 解析、主动关怀心跳或免打扰策略时读取。
---

# 主动触达引擎设计

## 1. 职责与非职责

- **负责**：维护一次性与 5 段 Cron 周期任务的持久化增删查改与精确时间唤醒；按免打扰时段、静默间隔与日上限驱动适度主动关怀判定循环。
- **不负责**：直接调用聊天通道发送消息或管理主对话锁（通过最小回调交由 `design-daemon` 统一串行执行与推送）。

## 2. 对外接口

### 构造与装配依赖

- `proactive.NewEngine(deps proactive.Dependencies) *proactive.Engine`
  - 注入依赖：`ScheduleStore`（SQLite 定时任务读写）、`StateStore`（守护状态键值读写）、`Config`（主动关怀开关、间隔、静默阈值、免打扰时段、日上限与时区）、`RunScheduled`（触发定时任务回调）、`RunHeartbeat`（触发主动关怀回调）

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Engine` | `Run(ctx context.Context) error` | 运行定时调度循环与主动关怀心跳循环，直至 `ctx` 取消后收尾退出 |
| `Engine` | `Create(ctx context.Context, input CreateInput) (Schedule, error)` | 校验一次性时间或 5 段 Cron，计算 `next_run_at` 落库并立即唤醒调度器 |
| `Engine` | `List(ctx context.Context) ([]Schedule, error)` | 返回全部定时任务及其下次触发时间与上次状态 |
| `Engine` | `Delete(ctx context.Context, idOrName string) (Schedule, error)` | 按 ID 或唯一名称删除定时任务并唤醒调度器重算 |
| `proactive` | `ParseCron(expr string) (CronSpec, error)` | 解析标准 5 段 Cron 表达式（分 时 日 月 周）并计算下一次触发时间 |
| `proactive` | `InQuietHours(now time.Time, window string) bool` | 判断指定本地时间是否处于免打扰时间窗（支持跨午夜区间） |

## 3. 依赖契约

- 消费的下层端口：`internal/storage/sqlite`
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`

## 4. 核心数据结构与状态不变量

- `Schedule`：`ID`、`Name`、`Kind`（`once` / `cron`）、`CronExpr`、`RunAt`、`Timezone`、`Prompt`、`Enabled`、`NextRunAt`、`LastRunAt`、`LastStatus`。
- 定时任务触发前必须先在 SQLite 中原子推进状态（`once` 置为停用，`cron` 推进至严格晚于当前时刻的下一触发点），再调用 `RunScheduled`，避免进程重启引发重复刷屏。
- 主动关怀每日计数以本地自然日键值持久化在 `daemon_state` 中，跨重启不重置当日配额。

## 5. 关键流程与并发/异常边界

- **正常流程**：查库获取最早 `next_run_at` -> 定时器精确休眠（同时监听 `wakeCh` 与 `ctx.Done()`）-> 到点推进状态 -> 执行回调。
- **并发与锁边界**：调度协程与心跳协程互不共享可变内存状态，通过容量为 1 的非阻塞 `wakeCh` 通知调度器重算等待时间。
- **失败与取消策略**：单次任务执行失败仅记录 `last_status` 与诊断日志，不终止调度循环；外层 `ctx` 取消时立刻停止新唤醒并等待在途回调退出。

## 6. 代码落点

- 根路径：`backend/internal/proactive`（具体文件清单见 `.architecture/directory.md`）

## 7. 关键取舍（前提与边界）

- **取舍 1（先推进触发点再执行任务）**：采用至多一次（at-most-once）推进语义，个人提醒与早报宁可偶发重启漏一次，也绝不能在故障重启时连发数十条重复推送。
- **取舍 2（内置轻量 5 段 Cron 解析器）**：不引入第三方定时框架，100 余行纯 Go 实现即可覆盖日常全部提醒与周期任务，且时区行为完全可控。
