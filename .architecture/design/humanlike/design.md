---
id: design-humanlike
layer: module
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-02, REQ-MEM-01, REQ-PROACT-02]
depends: [contract-error-protocol, contract-validation, design-config, design-platform]
read_when: 修改闲聊多气泡拆句节奏、半衰期情绪/精力状态机、表达学习、每日主观日记、视觉看图或 /humanlike 控制时读取。
---

# 独立拟人陪伴子系统（`humanlike`）设计

## 1. 职责与非职责

- **负责**：
  - 提供独立、可配置一键开关（`humanlike.enabled`）且支持运行期 `/humanlike [status|on|off|default]` 与 `/reload` 热重载的拟人陪伴引擎，将拟人化体验与核心工作助手链路解耦。
  - 提供**智能双模出站判定与多气泡连发节奏**（`auto | burst | stream`）：自动识别闲聊短回复与技术/长文/代码输出，闲聊时按口语边界拆分为多条短气泡、剥离独立短句末尾生硬句号并附加带随机抖动的打字停顿（严格尊重 QQ 被动 5 条 `msg_seq` 配额）；遇代码块、Markdown 列表/标题、超长文本或文件/搜索/Shell 等工作工具时瞬时升级回原生单气泡流式。
  - 维护**快慢变量情绪与昼夜精力状态机**（`<DataRoot>/humanlike/state.json`）：按指数半衰期自然衰减愉悦度与俏皮度，结合本地昼夜作息曲线计算精力与时段氛围，维护跨轮/跨天轻挂念（`openThreads`），并在私聊轮次后异步使用轻量后台模型（默认复用 `defaultModel`，如 `deepseek/deepseek-flash`）无阻塞微调情绪。
  - 规划并承接**表达方式学习**（`expressions.json`，从 `v:2` JSONL 轨迹异步提炼并按 CJK 二元组零延迟召回）、**第一人称主观日记**（`diary/YYYY-MM-DD.md`，跨天回扣与主动关怀联动）以及**多模态视觉看图**（基于 `deepseek-flash` 原生视觉能力理解私聊截图与表情包；私聊表情包收藏由主人显式触发 `sticker_save`）。
  - 仅在私聊作用域（`RoomC2C`）向系统提示词 Section 2 动态区输出紧凑的 `## Live Mind` 心境块，严格保护 Section 1 静态前缀缓存命中率与群聊隐私隔离。
- **不负责**：
  - 不直接持有聊天渠道句柄、不直接发起 HTTP 渠道调用、不直接读写 SQLite 元数据库或操作 `engine` 房间锁。
  - 不侵入多智能体群聊房间（`RoomGroup`），不在群聊中泄露私聊情绪、日记或表达库。
  - 不在未经主人明确要求时自动静默抓取并保存私聊图片（表情包入库由主人显式触发 `sticker_save`）。

## 2. 对外接口

### 构造与装配依赖

- `NewService(dir string, cfgHolder *config.Holder, completeFn CompleteJSONFunc) *Service`
  - 注入依赖：`dir`（`<DataRoot>/humanlike` 持久化根目录）、`cfgHolder`（无锁读取实时 `HumanLikeConfig`，自动响应 `/reload`）、`completeFn`（最小结构化 JSON 模型调用回调，由 `bootstrap` 绑定至 `humanlike.utilityModel` 或默认模型）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `humanlike` | `ShouldStreamImmediate(text string, cfg config.HumanLikeDeliveryConfig, hasWorkTool bool) bool` | 判断当前输出是否应立即切回单气泡原生流式（受 `mode`、工作工具标记、字数阈值与代码块/列表特征约束） |
| `humanlike` | `PlanBurst(reply string, maxBubbles int, cfg config.HumanLikeDeliveryConfig) []BurstBubble` | 将闲聊回复按口语边界切分为 `1..maxBubbles` 条短气泡，执行短句去句号并计算拟人打字停顿 |
| `humanlike` | `StickerPause() time.Duration` | 生成文字气泡收尾后追加表情包气泡前的自然短停顿 |
| `Service` | `Config() config.HumanLikeConfig` | 返回叠加运行期 `/humanlike on\|off` 覆盖后的生效配置快照 |
| `Service` | `Enabled() bool` | 判断拟人陪伴子系统当前是否处于启用状态 |
| `Service` | `SetEnabledOverride(enabled *bool)` | 设置或清除运行期拟人总开关覆盖（`nil` 恢复跟随 `config.yaml`） |
| `Service` | `Reload()` | 从磁盘无锁重读并刷新 `state.json` 等持久化拟人状态 |
| `Service` | `MoodSnapshot(now time.Time) MoodSnapshot` | 按当前本地时刻计算半衰期衰减、昼夜精力与未过期挂念后的只读心境快照 |
| `Service` | `PromptBlock(now time.Time) string` | 渲染注入系统提示词 Section 2 动态区的 `Live Mind` 文本块；关闭时返回空串 |
| `Service` | `StatusText(now time.Time) string` | 渲染供 `/humanlike` 斜杠指令查看的开关、出站节奏与实时心境摘要 |
| `Service` | `ObserveC2CTurn(ctx context.Context, userText, assistantText string)` | 私聊轮次完成后按最小间隔节流触发异步情绪状态更新，绝不阻塞主回复路径 |

## 3. 依赖契约

- 消费的下层端口：`backend/internal/config`、`backend/internal/platform` 及 Go 标准库（通过 `CompleteJSONFunc` 函数回调解耦 `engine` 与 `modelcall`）。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B2 `humanlike` 配置段校验与范围约束）。

## 4. 核心数据结构与状态不变量

- **独立可读持久化布局（`<DataRoot>/humanlike/`）**：
  - `state.json`：`MoodState`（`valence` 愉悦度 `[-1,1]`、`playfulness` 俏皮度 `[0,1]`、`moodLabel`、`currentContext`、`openThreads` 最多 4 条带 `expiresAt`、`updatedAt`），每次写入走同目录临时文件 `Sync + Rename` 原子落盘。
  - `expressions.json`（Phase 2）：动态学习与手工维护的 `(situation, style, weight, source)` 表达习惯库（上限 60 条，手工条目永不淘汰），按纯 Go CJK 二元组实时召回 Top-K。
  - `diary/YYYY-MM-DD.md`（Phase 2）：每日第一人称主观短日记（150~250 字），近 2 天摘要注入私聊动态区并与主动关怀心跳联动回扣。
- **半衰期情绪衰减不变量**：
  - 读取情绪时按 `dt = now - updatedAt` 执行确定性指数衰减：`v(t) = baseline + (v0 - baseline) * 0.5^(dt / halfLife)`（默认愉悦度半衰期 4h、俏皮度半衰期 6h）；超时超过两倍半衰期后自动回落至当前时段基线心境，既保留情绪余温又避免情绪永久卡死。
  - 精力 `energy` 按本地 24 小时昼夜曲线动态计算（深夜低缓、白天清醒、午间松弛、傍晚柔和），自动影响语气节奏。
- **双模出站与被动配额不变量**：
  - `delivery.mode == "auto"` 下，首轮私聊回复在本地短缓冲；一旦检测到代码块、Markdown 标题/列表、正文超过 `burstMaxRunes`（默认 160 字）或调用了工作类工具，立即懒创建 `ThrottledStream` 切入原生流式；否则生成结束后按 `PlanBurst` 分条送出。
  - QQ 通道受单条 `msg_id` 最多 5 次 `msg_seq` 限制：无表情包时文字气泡上限 `<= 4`，含待发表情包时自动收紧至 `<= 3`，为表情包气泡留出确定性被动序号。
- **Prompt Cache 与隐私隔离不变量**：
  - `PromptBlock` 仅在 `RoomKind == RoomC2C` 时拼入 Section 2 动态区，位于静态 `AGENT.md` + `Skills` + `Sticker Library` 之后，零缓存击穿且对群聊完全不可见。

## 5. 关键流程与并发/异常边界

- **热路径双模出站流程**：`SubmitUserTurn` 期间 `turnDisplay` 持短锁记录增量与工作工具标记 -> 命中流式升级阈值时按需拉起 `ThrottledStream` -> 轮次结算时若未起流且处于拟人连发模式，按 `PlanBurst` 逐条停顿发送（停顿期间响应 `ctx.Done()` 与停机取消）-> 如有待发表情包，短停顿 `StickerPause` 后追加图片气泡 -> 异步调用 `ObserveC2CTurn`。
- **并发与锁边界**：`Service.mu` 仅保护内存态 `state`、`enabledOver` 与节流时间戳；磁盘读写与 `completeFn` 模型调用均在无锁后台协程执行，并由 `atomic.Bool`（`updating`）保证同一时刻至多 1 个后台情绪更新任务在途，不积压协程。
- **异常与降级边界**：`state.json` 缺失或损坏时自动回退至默认基线状态，不阻断启动；后台模型调用超时（15s）、返回非法 JSON 或网络波动时静默跳过本次更新并保留上次状态，对用户主聊天零影响；`humanlike.enabled: false` 时彻底跳过缓冲与心境注入。

## 6. 代码落点

- 根路径：`backend/internal/humanlike/`（具体文件清单、配置接入与调用方映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（闲聊短缓冲分条连发 + 技术回答瞬时升级流式）**：相比全局单气泡流式或全局全量等待，短缓冲在 500ms 级快模型（`deepseek-flash`）下几乎无感，既彻底消除闲聊单气泡小作文与 QQ `40111001` 流式前缀风险，又保证长代码输出立刻享有流式首字体验。
- **取舍 2（情绪/日记/视图统一复用 `deepseek-flash` 且后台异步执行）**：在单一高性价比多模态快模型上统一承接主聊、情绪微调、后续日记与视觉理解，避免维护多套异构后台模型配置，同时用节流与并发防重入确保后台任务不拖慢交互。
- **取舍 3（纯文本状态文件 + 显式私聊收图）**：拟人状态直接以 JSON/Markdown 存放于 `<DataRoot>/humanlike/`，可随时人工审阅编辑且零数据库迁移负担；表情包收藏在私聊保持由主人显式触发，避免误存隐私截图。
