---
id: design-proactive
layer: module
access: read-only
covers: [REQ-PROACT-01, REQ-PROACT-02]
depends: [contract-error-protocol, contract-validation, design-storage, design-engine]
read_when: 修改 5 段 Cron 解析、过期一次性任务收敛、隔离定时调度循环或默认开启的双冷却主动关怀心跳时读取。
---

# 主动触达与定时调度（`proactive`）设计

## 1. 职责与非职责

- **负责**：
  - 提供标准 5 段 Cron 表达式解析、校验、下次触发时刻推进与免打扰时段（`HH:MM-HH:MM`，支持跨午夜）判定原语。
  - 驱动持久化定时任务调度循环：按 SQLite `schedules` 表中最近的 `next_run_at` 精确休眠唤醒（任务增删时即时唤醒重算），对超过 `missedOnceTtlMinutes`（默认 30 分钟）的过期一次性任务自动跳过停用（释放活跃同名占用），对正常到点任务原子推进下次时刻并派发至隔离执行回调（`Engine.RunJob`）。
  - 驱动**默认开启**的主动关怀心跳循环：检查免打扰时段、当日发送上限以及**双冷却条件**（同时满足 `now - last_user_chat_at >= minIdleMinutes` 且 `now - last_heartbeat_at >= cooldownMinutes`，默认均为 180 分钟），达标后触发私聊关怀回调，仅在实际发出主动消息后原子递增日计数并刷新 `last_heartbeat_at`。
- **不负责**：
  - 不直接持有聊天渠道句柄、不直接拼装提示词或调用模型（通过最小执行与推送回调与 `engine` / `daemon` 解耦）。
  - 不直接操作记忆文件或轨迹文件。

## 2. 对外接口

### 构造与装配依赖

- `NewScheduler(deps Dependencies) *Scheduler`
  - 注入依赖（`Dependencies`）：`Store`（由 `*sqlite.Database` 实现的最小持久化接口）、`Config *config.Holder`（无锁读取实时主动配置快照，自动响应 `/reload`）、`RunScheduled func(ctx context.Context, job core.Schedule) error` 与 `RunHeartbeat func(ctx context.Context, info HeartbeatInfo) (sent bool, err error)` 最小回调。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Scheduler` | `Run(ctx context.Context) error` | 启动定时任务唤醒循环与主动关怀心跳循环，响应 `ctx` 取消并等待在途隔离任务优雅退出 |
| `Scheduler` | `Create(ctx context.Context, input CreateInput) (core.Schedule, error)` | 校验并创建一次性或 5 段 Cron 定时任务，并即时唤醒调度循环重算最近 `next_run_at` |
| `Scheduler` | `List(ctx context.Context) ([]core.Schedule, error)` | 查询当前全部已持久化定时任务列表 |
| `Scheduler` | `Delete(ctx context.Context, idOrName string) (core.Schedule, error)` | 按 ID 或名称删除定时任务并唤醒调度循环重算定时器 |
| `Scheduler` | `Toggle(ctx context.Context, idOrName string, enabled bool) (core.Schedule, error)` | 暂停或恢复指定定时任务，恢复时重算未来触发时间并唤醒调度循环 |
| `Scheduler` | `RecordUserChat(ctx context.Context, at time.Time) error` | 主人在私聊发消息时刷新 `daemon_state["last_user_chat_at"]`，重置静默计时 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/config`、`backend/internal/platform`（通过 `Store` 接口解耦 `storage/sqlite`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B2 主动配置与 B5 Cron 校验）。

## 4. 核心数据结构与状态不变量

- **双冷却防刷屏不变量（主动关怀）**：
  - 默认配置：`enabled: true`，`intervalMinutes: 60`，`minIdleMinutes: 180`，`cooldownMinutes: 180`，`quietHours: "23:00-08:30"`，`maxPerDay: 3`；
  - 必须**同时**满足以下 5 项条件才触发 `RunHeartbeat`：
    1. 心跳已启用；
    2. 不在免打扰时段内；
    3. 当日 `heartbeat_count < maxPerDay`；
    4. 距主人上次私聊 `now - last_user_chat_at >= minIdleMinutes`；
    5. 距上次发出主动关怀 `now - last_heartbeat_at >= cooldownMinutes`；
  - 仅在 `RunHeartbeat` 实际发送消息（非静默 `[NO_REPLY]`、非忙态跳过）后，经 `Store.SetStates` 原子更新当日计数与 `last_heartbeat_at`，杜绝连续每小时突发轰炸。
- **一次性定时任务过期收敛不变量**：
  - 停机重启或唤醒发现某 `kind == "once"` 任务已过期且 `now - run_at > missedOnceTtlMinutes`：不执行该任务，原子更新 `enabled = 0, last_status = "expired_skipped"`；
  - 过期周期任务（`kind == "cron"`）直接基于 `now` 推进到下一个未来触发时刻，不补发历史欠账。
- **隔离并发派发不变量**：到点定时任务先在 SQLite 完成 `AdvanceSchedule`，再在受并发上限保护的独立协程派发 `RunJob`，确保单次耗时定时任务绝不拖延后续其他准点提醒，也不阻塞私聊对话。

## 5. 关键流程与并发/异常边界

- **定时唤醒主循环**：`读取全部 enabled 任务 -> 对过期 once 判定跳过或立即执行、推进 next_run_at -> 选最近触发时刻设置 timer -> 等待 timer / notifyCh / ctx.Done() -> 循环`。
- **并发与锁边界**：配置热更新经短互斥锁或原子值保护；所有 SQLite 读写与 `RunJob`/`RunHeartbeat` 回调均在无锁状态下执行；关闭时等待在途隔离任务在关机预算内收敛。
- **失败与取消边界**：单次定时任务执行失败更新 `last_status = "failed"` 并记录脱敏错误与推送简报，不影响周期任务后续轮次；主动关怀若遇房间忙、模型故障或 `[NO_REPLY]` 则不消耗当日配额也不写轨迹。

## 6. 代码落点

- 根路径：`backend/internal/proactive/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（默认开启主动关怀并用“用户静默 + 上次关怀”双冷却护航）**：让个人伴侣开箱即具温度，同时用硬冷却不变量防止在用户长时间静默期间每小时连续触发多次主动问候。
- **取舍 2（先原子推进数据库触发时间再派发隔离运行）**：即使任务中途宿主机崩盘重启也不会重复无限重跑同一闹钟，配合 `missedOnceTtlMinutes` 确保长停机恢复后体验克制自然。
