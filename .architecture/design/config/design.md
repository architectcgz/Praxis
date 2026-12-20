---
id: design-config
layer: module
access: read-only
covers: [REQ-MODEL-01, REQ-MODEL-02, REQ-CHAN-01, REQ-MEM-01, REQ-TOOL-01, REQ-TOOL-02]
depends: [contract-error-protocol, contract-validation, design-core, design-platform]
read_when: 修改数据根目录解析、首启模板初始化、config.yaml、secrets.env、AGENT.md 解析校验或配置快照热重载时读取。
---

# 配置与人设加载（`config`）设计

## 1. 职责与非职责

- **负责**：
  - 统一解析数据根目录（`--data-dir` > `PRAXIS_DATA_DIR` > `~/.praxis`，全仓唯一 `ResolveDataRoot` 入口）及其全部标准子路径，天然支撑同机以不同 `--data-dir` 并行运行多个独立 Agent 进程。
  - 首启或执行 `praxis init` 时原子补齐带注释的 `config.yaml`、`secrets.env`（`0600` 权限，含 `TELEGRAM_BOT_TOKEN`、`QQ_APP_ID` 与 `QQ_CLIENT_SECRET` 占位）、默认主 Agent 人设 `agents/primary/AGENT.md` 与 `memory/profile.md`，不覆盖已有用户文件。
  - 加载并按 B2 契约校验单一主配置 `config.yaml`、密钥文件 `secrets.env`（配合 OS 环境变量解析 `${VAR}` 占位符）及 `agents/<id>/AGENT.md` 人设（必含 `primary`，可选含用于本地 `ask_agent` 的辅助人设），组装不可变 `*Snapshot` 并经 `Holder` 支持无锁原子读取与 `/reload` 热重载。
- **不负责**：
  - 不在运行期反向写回修改 `config.yaml` 或 `secrets.env`（`/model` 临时切换仅持久化在 SQLite `rooms` 表，主人配对状态持久化在 `daemon_state` 表）。
  - 不负责 `SKILL.md` 扫描（归属 `design-skill`），不建立网络或数据库连接。

## 2. 对外接口

### 构造与装配依赖

- `ResolveDataRoot(override string) (DataRoot, error)`：唯一数据根目录解析入口。
- `NewHolder(initial *Snapshot) *Holder`：以 `atomic.Pointer[Snapshot]` 持有不可变配置快照供全局无锁读取与热重载。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `config` | `ResolveDataRoot(override string) (DataRoot, error)` | 全仓唯一数据目录与全部标准子路径解析入口（含 `tmp/tool-output`、`logs/corrupt`） |
| `config` | `EnsureDefaults(ctx context.Context, root DataRoot) error` | 首启或 `praxis init` 补齐缺失的 `config.yaml`、`secrets.env`（`0600`）、`agents/primary/AGENT.md` 与 `memory/profile.md` |
| `config` | `Load(ctx context.Context, root DataRoot) (*Snapshot, error)` | 一次加载并校验 `secrets.env`、`config.yaml` 与 `agents/*/AGENT.md`，返回冻结只读快照 |
| `Holder` | `Get() *Snapshot` | 无锁原子获取当前生效的不可变配置快照 |
| `Holder` | `Reload(ctx context.Context) (*Snapshot, error)` | 重新加载校验并原子替换快照，失败时保持旧快照不变 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`gopkg.in/yaml.v3`。
- 遵守的共享契约：`contract-error-protocol`（`ErrConfig` / `ErrInvalid`）、`contract-validation`（B2 配置边界一次校验）。

## 4. 核心数据结构与状态不变量

- **`DataRoot`**：统一给出 `HomeDir`、`Root`、`ConfigFile`（`config.yaml`）、`SecretsFile`（`secrets.env`）、`DatabaseFile`（`praxis.db`）、`LogFile`（`praxis.log`）、`LockFile`（`praxis.lock`）、`AgentsDir`、`SkillsDir`、`MemoryDir`、`TranscriptsDir`、`ToolOutputDir`（`tmp/tool-output`）、`CorruptLogsDir`（`logs/corrupt`）。
- **`Snapshot` 顶层结构（对应 `config.yaml`）**：
  - `workDir` / `defaultModel` / `providers`（每个服务商含 `protocol`、`baseUrl`、`apiKey`、`headers`、`capabilities` 与 `models` 列表）；
  - `telegram`（`TelegramConfig`）：
    - `enabled`（`bool`）、`botToken`（`${TELEGRAM_BOT_TOKEN}`）、`ownerUserId`（可选静态主人 Telegram 数字 ID）、`allowedGroupIds`（可选静态允许的群 chat ID 列表，首条消息自动绑定）；
    - `stream`（默认 `true`）、`streamIntervalMs`（默认 `600`）、`debounceMs`（默认 `800`）、`groupMaxBotHops`（默认 `5`）、`apiBaseUrl`（默认 `"https://api.telegram.org"`）；
  - `qq`（单机器人 `QQConfig`）：
    - `enabled`（`bool`）、`appId`、`clientSecret`（`${QQ_CLIENT_SECRET}`）、`ownerOpenId`（可选静态主人 OpenID）、`sandbox`（`bool`）；
    - `stream`（默认 `true`）、`markdown`（`auto | on | off`，默认 `auto`）、`streamIntervalMs`（默认 `400`）、`debounceMs`（默认 `1200`）；
  - `approval`（`mode: ask|auto|bypass`、`timeoutSeconds` 默认 `300`、`allowlist`、`reviewModel`、`maxAutoRetries`）；
  - `proactive`（`timezone`、`missedOnceTTLMinutes` 默认 `30`、`defaultSchedulePolicy`、`heartbeat{enabled: true, intervalMinutes: 60, minIdleMinutes: 180, cooldownMinutes: 180, quietHours: "23:00-08:30", maxPerDay: 3}`）；
  - `proxy`（`mode: environment|direct|explicit`、`url`）；
  - `skills`（`trustedWorkspaces` 默认空）；
  - `rooms`（`RoomsConfig`：`turnTimeoutSeconds`、`profileBudgetBytes`、`roomMemoryMaxBytes`、`agentMemoryMaxBytes`）；
  - `mcpServers`（每项含传输类型、`allowTools`/`denyTools` glob、`trustReadOnly` 默认 `false`）；
  - `agents`（自 `agents/<id>/AGENT.md` 加载的 `core.AgentDefinitions`，必含 `primary`）。
- **密钥隔离不变量**：所有 `${VAR}` 优先读取 `secrets.env`（保证 `/reload` 实时生效），未命中则回退读取进程环境变量，均未定义时展开为空串 `""`（`$${VAR}` 转义为字面量 `${VAR}`）；缺失必填凭据时按 B2 规则报错并严禁打印凭据值。
- **单机器人渠道校验不变量**：启用 `telegram` 时 `botToken` 必非空、`groupMaxBotHops` 须在 `0..20` 范围内（`0` 表示不响应同伴机器人接力）、`apiBaseUrl` 为合法 HTTP(S) 地址；启用 `qq` 时 `appId` 与 `clientSecret` 必非空且 `markdown` 属于 `auto|on|off`。两个渠道彼此独立，可单独启用或同时启用。

## 5. 关键流程与并发/异常边界

- **正常流程**：`ResolveDataRoot -> 读取 secrets.env -> 解析 config.yaml 并展开 ${VAR} -> 扫描 agents/*/AGENT.md 解析 frontmatter -> 交叉校验模型/渠道/审批/时段引用 -> 返回不可变 *Snapshot`。
- **并发与锁边界**：`Snapshot` 全部字段不可变，由 `Holder` 经 `atomic.Pointer` 无锁共享；`/reload` 在后台完成全量新配置校验无误后才原子替换，失败时旧快照毫发无损。
- **失败与取消边界**：文件缺失归 `ErrConfig`，YAML 语法或交叉引用非法归 `ErrConfig` / `ErrInvalid` 并明确指出文件名与字段路径，不把配置错误伪装成空配置。

## 6. 代码落点

- 根路径：`backend/internal/config/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（每进程单主配置 + `--data-dir` 物理隔离多实例）**：多 Agent 协作通过多个独立 `--data-dir` 进程完成，每份 `config.yaml` 仅声明本进程自己的单个 Telegram Bot 与单个 QQ Bot，结构扁平直白，配置清晰直观。
- **取舍 2（单一 `config.yaml` + `secrets.env` 统一配置与密钥）**：YAML 支持注释与清晰层级，所有密钥经 `${VAR}` 隔离在 `0600` 权限文件中，兼顾人类可读性、安全分享配置模板与容器环境变量部署。
- **取舍 3（忽略未知 YAML 字段，只强校验系统真实消费字段）**：保持向前兼容与手动扩展友好度，避免无害字段阻断升级。
