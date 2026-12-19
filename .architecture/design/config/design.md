---
id: design-config
layer: module
access: read-only
covers: [REQ-MODEL-01, REQ-MODEL-02, REQ-CHAN-01, REQ-MEM-01, REQ-TOOL-01, REQ-TOOL-02]
depends: [contract-error-protocol, contract-validation, design-core, design-platform]
read_when: 修改数据根目录解析、首启模板初始化、config.yaml、secrets.env、AGENT.md 解析校验或配置快照加载时读取。
---

# 配置与人设加载（`config`）设计

## 1. 职责与非职责

- **负责**：
  - 统一解析数据根目录（`--data-dir` > `PRAXIS_DATA_DIR` > `~/.praxis`，全仓唯一 `ResolveDataRoot` 入口）及其全部标准子路径。
  - 首启或执行 `praxis init` 时原子补齐带注释的 `config.yaml`、`secrets.env`（`0600` 权限）、默认 `agents/primary/AGENT.md` 与基础目录，不覆盖已有用户文件。
  - 加载并按 B2 契约校验单一主配置 `config.yaml`、密钥文件 `secrets.env`（配合 OS 环境变量解析 `${VAR}` 占位符）及 `agents/<id>/AGENT.md` 全部人设（YAML frontmatter + Markdown 提示词），组装出不可变只读 `Config` 快照，同时支持热重载重新加载。
  - 提供 `Doctor` 配置自检能力，清晰报告缺失密钥、语法错、模型目录为空或机器人配置异常。
- **不负责**：
  - 不在运行期反向写回修改 `config.yaml` 或 `secrets.env`（`/model` 临时切换仅持久化在 SQLite `rooms` 表）。
  - 不负责 `SKILL.md` 扫描（归属 `design-skill`），不建立网络或数据库连接。

## 2. 对外接口

### 构造与装配依赖

- 无常驻状态包；调用方按数据根目录调用包级初始化与加载函数产出不可变值对象。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `config` | `ResolveDataRoot(flagDir string) (DataPaths, error)` | 全仓唯一数据目录与全部标准子路径解析入口（含 `tmp/tool-output`、`logs/corrupt`） |
| `config` | `EnsureDefaults(paths DataPaths) (InitReport, error)` | 首启或 `praxis init` 补齐缺失的 `config.yaml`、`secrets.env`（`0600`）与默认 `primary/AGENT.md` |
| `config` | `Load(paths DataPaths) (*Config, error)` | 一次加载并校验 `secrets.env`、`config.yaml` 与全部 `agents/*/AGENT.md`，返回冻结只读配置 |
| `config` | `LoadReloadable(paths DataPaths) (*ReloadableConfig, error)` | 供 `/reload` 热重载模型目录、人设、主动策略与审批白名单，不改动需重启的网络连接绑定 |
| `config` | `Diagnose(paths DataPaths) []CheckItem` | 供 `praxis doctor` 执行配置文件、密钥变量、人设与工作目录完整性诊断 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`gopkg.in/yaml.v3`。
- 遵守的共享契约：`contract-error-protocol`（`ErrConfig` / `ErrInvalid`）、`contract-validation`（B2 配置边界一次校验）。

## 4. 核心数据结构与状态不变量

- **`DataPaths`**：统一给出 `Root`、`ConfigFile`（`config.yaml`）、`SecretsFile`（`secrets.env`）、`DBFile`（`praxis.db`）、`LogFile`（`praxis.log`）、`LockFile`（`praxis.lock`）、`AgentsDir`、`SkillsDir`、`MemoryDir`、`TranscriptsDir`、`SpillDir`（`tmp/tool-output`）、`CorruptDir`（`logs/corrupt`）。
- **`Config` 顶层结构（对应 `config.yaml`）**：
  - `providers` / `models` / `defaultModel` / `reviewModel`（含按模型覆写的 `ModelCapabilities` 与自定义 `baseUrl`）；
  - `network`（`proxyMode: environment|direct|explicit`、`proxyUrl`）；
  - `channels.qq`（`bots: []QQBotConfig` 支持 1..5 个机器人，各自 `id`/`appId`/`clientSecret`/`agentId`/`isPrimary`、`markdown: auto|on|off`、`stream`、`debounceMs`、`allowProactiveFallback`）；
  - `approval`（`mode: ask|auto|bypass`、`timeoutSeconds` 默认 300、`allowTools`、`allowShellPrefixes`）；
  - `tools`（`workDir`、`trustedSkillWorkspaces` 默认空）；
  - `proactive`（`timezone`、`missedOnceTtlMinutes` 默认 30、`heartbeat{enabled: true, intervalMinutes: 60, minIdleMinutes: 180, cooldownMinutes: 180, quietHours: "23:00-08:30", maxPerDay: 3}`）；
  - `mcp`（`servers` 列表，每项含传输类型、`allowTools`/`denyTools` glob、`trustReadOnly` 默认 `false`）；
  - `agents`（自 `agents/<id>/AGENT.md` 加载的 `map[string]core.AgentSpec`，至少包含 `primary`）。
- **密钥隔离不变量**：所有 `${VAR}` 优先读取进程环境变量，未命中则读取 `secrets.env`；解析失败返回 `ErrConfig(missing_secret)` 仅指出变量名，严禁打印变量值。
- **Bot 池不变量**：启用 QQ 渠道时机器人数量必须在 `1..5` 之间，`id` 与 `appId` 均全局唯一，且恰好指定 1 个主机器人承载私聊 C2C。

## 5. 关键流程与并发/异常边界

- **正常流程**：`ResolveDataRoot -> 读取 secrets.env -> 解析 config.yaml 并展开 ${VAR} -> 扫描 agents/*/AGENT.md 解析 frontmatter -> 交叉校验模型/Bot/Agent/时段引用 -> 返回不可变 *Config`。
- **并发与锁边界**：加载产物全部不可变，运行期由 `bootstrap.Runtime` 经 `atomic.Pointer` 无锁共享；`/reload` 在后台完成全量新配置校验无误后才原子切换，失败时旧快照毫发无损。
- **失败与取消边界**：文件缺失归 `ErrConfig(missing_file)`，YAML 语法或交叉引用非法归 `ErrConfig(invalid_schema)` 并明确指出文件名与字段路径，不把配置错误伪装成空配置。

## 6. 代码落点

- 根路径：`backend/internal/config/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（单一 `config.yaml` + `secrets.env` 统一配置与密钥）**：YAML 支持注释、多行与清晰层级，所有密钥统一经 `${VAR}` 隔离在 `0600` 权限文件中，兼顾人类可读性、安全分享配置模板与容器环境变量部署。
- **取舍 2（忽略未知 YAML 字段，只强校验系统真实消费字段）**：保持向前兼容与手动加注释/扩展字段的友好度，避免无害字段阻断升级。
- **取舍 3（将超长工具输出溢盘目录纳入 `DataPaths.SpillDir`）**：放在 `<DataRoot>/tmp/tool-output` 避免同机运行多 `--data-dir` 实例在系统 `/tmp` 发生文件碰撞，同时便于 `PathGuard` 精确放行只读。
