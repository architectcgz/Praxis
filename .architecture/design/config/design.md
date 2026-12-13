---
id: design-config
layer: module
access: read-only
covers: [REQ-WS-02, REQ-MODEL-01, REQ-MODEL-02, REQ-TOOL-02]
depends: [contract-error-protocol, contract-validation, design-core]
read_when: 开发或修改本地配置文件路径、首启默认补齐或模型/凭据/Agent/工具/设置加载校验时读取。
---

# 本地配置（`config`）设计

## 1. 职责与非职责

- **负责**：
  - 定位固定数据根目录 `.praxis/` 及 `.praxis/config/` 下全部配置文件路径（不提供环境变量覆写）。
  - 首次启动时以不覆写方式（`O_EXCL`）自动补齐缺失的基础配置文件及必需的默认 `agents/primary/AGENT.md`、`agents/delegate/AGENT.md`。
  - 启动时一次性只读加载并校验模型目录、Provider 凭据、Agent 定义、工具启停和全局设置，产出全进程不可变共享 `*Config` 对象；修改本地配置文件后重启应用生效。
- **不负责**：
  - 不提供配置写回、界面配置页或运行期热重载（本地文件是唯一编辑来源）。
  - 不向调用方返回面向界面拼接好的 `PublicMessage` 文本（只返回稳定错误码与受控结构化参数）。

## 2. 对外接口

### 构造与装配依赖

- 纯包级只读加载函数，无可变全局状态；全量加载时注入最小只读视图 `ToolRegistryView`（用于核验 `tools.json` 中工具已注册且非系统内置，避免与 `tools` 包形成强耦合）。
- 产出只读共享结构体 `*Config`（含可选已解析 `TitleModel *core.ModelConfig`、`Catalog *core.ModelCatalog`、`Credentials`（仅按 `providerID` 查询，不提供全量明文遍历）、`Agents core.AgentDefinitions`、`EnabledTools map[string]bool`、`Settings`（仅保留运行期消费的 `ApprovalMode` 与 `Proxy`））。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `config` | `ResolveDataRoot() (DataRoot, error)` | 解析固定 `.praxis/` 数据根目录与 `.praxis/config/` 下全部子路径（不提供环境变量覆写） |
| `DataRoot` | `EnsureDirectories() error` | 准备用户数据根与配置目录，不创建项目或会话历史目录 |
| `DataRoot` | `InitializeDefaults(ctx) error` | 首启以不覆写方式（`O_EXCL`）补齐基础 JSON 与默认 `agents/primary/AGENT.md`、`agents/delegate/AGENT.md` |
| `config` | `Load(ctx, root DataRoot, registry ToolRegistryView) (*Config, error)` | 聚合只读加载并交叉校验全部配置文件，产出全进程不可变 `*Config` |
| `config` | `LoadModels(ctx, root DataRoot) (*core.ModelCatalog, Credentials, error)` | 解析 `models.json` 与 `auth.json`（顶层严检语法并按 `models.json` 已配置 Provider 按需解码校验 `api_key` 凭据），校验协议枚举、窗口/输出上限、默认模型与推理档位合法性 |
| `config` | `LoadAgents(ctx, root DataRoot) (core.AgentDefinitions, error)` | 解析 `agents/<id>/AGENT.md`（YAML frontmatter + 正文），核验必需存在非符号链接的 `primary` 与 `delegate` |
| `config` | `LoadTools(ctx, root DataRoot, registry ToolRegistryView) (map[string]bool, error)` | 解析 `tools.json` 启停开关，校验工具名已注册且非系统内置，未配置项默认启用 |
| `config` | `LoadSettings(ctx, root DataRoot) (Settings, *core.ModelChoice, error)` | 加载运行期 `Settings`（审批默认与代理策略）及待模型目录解析的可选标题模型选择 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`ModelCatalog`、`ModelChoice`、`AgentDefinition`、`ApprovalMode`、`Error`）、`go.yaml.in/yaml/v3`。
- 遵守的共享契约：`contract-error-protocol`（工具注册查询通过最小只读接口 `ToolRegistryView` 注入，避免与 `tools` 形成强耦合）。

## 4. 核心数据结构与状态不变量

- **固定配置文件布局（`.praxis/config/`）**：
  - `models.json`：分组、Provider（`id`/`displayName`/`baseUrl`）、模型能力（`id`/`displayName`/`groupId`/`apiFormat`/`contextWindow`/`maxOutputTokens`/`reasoningLevels`/`defaultReasoningLevel`/`thinking`）及可选 `defaultModel`。
  - `auth.json`：顶层 JSON 对象按 `providerID -> { type: "api_key", key }` 组织，与模型目录物理隔离；顶层解码为 `map[string]json.RawMessage` 后仅对 `models.json` 中已配置的 `providerID` 按需解码校验 `api_key` 类型与非空无控制字符密钥，自动忽略 `$schema` 等未知顶层键及未被引用的旧 Provider 条目；已配置但缺失凭据保持调用期缺凭据语义。
  - `tools.json`：`{ tools: { <toolName>: { enabled: bool } } }`，未声明的已注册可配置工具默认启用。
  - `settings.json`：全局 `approvalMode` 缺省 `ask`，`proxyMode` 缺省 `environment`，可选 `direct`、`explicit` 与 `proxyUrl`。可选 `titleModel` 使用 `core.ModelChoice` 的提供方、模型与推理档位。省略时关闭智能命名，不回退到主模型或全局默认模型。
  - `LoadSettings` 将未解析的可选 `titleModel`（`*core.ModelChoice`）作为第二返回值交给 `Load` 经模型目录核验并解析为 `Config.TitleModel *core.ModelConfig`，运行期 `Settings` 仅保留 `ApprovalMode` 与 `Proxy`；显式配置标题模型但引用或档位无效时返回 `configuration.invalid`。仅普通标题不依赖模型；运行时标题调用失败不影响主任务。
  - `agents/<id>/AGENT.md`：YAML frontmatter（`name` 必填、`description` 可选）+ Markdown 指令正文；必需存在 `primary` 与 `delegate`。
- **“只校验我们需要的部分”原则**：
  - 忽略 JSON 与 YAML frontmatter 中的未知多余字段（不启用 `DisallowUnknownFields` / `KnownFields(true)`），`auth.json` 亦按 `models.json` 已配置 Provider 集合按需解码条目，允许用户添加 `$schema`、注释字段、自定义标签或保留未被引用的旧 Provider，并兼容版本字段演进。
  - 严格校验 JSON/YAML 基础语法、无尾随脏数据，以及本系统实际消费字段的必填性与业务语义：合法协议枚举、正数窗口与输出上限、合法 HTTP/HTTPS URL、`defaultModel` 与 `defaultReasoningLevel` 存在性、有效 `api_key` 非空密钥、已注册且非系统内置的工具名、非符号链接的必需 Agent 目录与非空指令。
  - 面向展示的文本字段（`displayName`、Agent `name` 与正文外围空白）在加载边界统一 `TrimSpace` 一次，不因前后多打空格报错；API Key 原样保留不裁剪。

## 5. 关键流程与并发/异常边界

- **正常流程**：`ResolveDataRoot -> EnsureDirectories -> InitializeDefaults(仅首次启动补缺) -> Load(依次只读解析 models/auth/agents/tools/settings 并交叉校验) -> 返回不可变 *Config`。
- **并发与锁边界**：`Load` 在进程启动期构建唯一 `*Config` 且发布后永不修改，包内无全局可变状态与锁，运行期全进程无锁只读共享。
- **失败与取消策略**：
  - 严格区分两类稳定错误码：
    - `configuration.read_failed`（文件缺失/权限/读 I/O 失败）：携带受控参数 `{ path }`；
    - `configuration.invalid`（语法错、类型错或语义校验失败）：携带受控参数 `{ path, field?, reason?, offset? }`。
  - 严禁构造 `PublicMessage`，严禁把配置原文、API Key 或底层解析器自由文本塞入 `Params`；完整原始错误链仅写入 `praxis.log`。

## 6. 代码落点

- 根路径：`backend/internal/config/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（只校验消费字段、放行未知字段）**：假设用户直接手改配置文件并可能放置 `$schema` 或个人备注，放行未知字段可避免无谓启动失败并提升版本演进兼容性；代价是可选字段拼写错误（如 `proxy_url`）不会在加载期报错，而是走默认值。
- **取舍 2（首启一并补齐 `primary` 与 `delegate` 默认模板）**：使用 `O_EXCL` 只补缺不覆写，让空数据目录开箱可启动、仅需补填模型与密钥即可工作，避免用户手建必需 Markdown 文件。
- **取舍 3（结构化 `{ code, params }` 替代 `PublicMessage`）**：配置错误只输出稳定码与白名单参数（文件路径、字段名、受控原因码），文案渲染交由桌面 React 或未来 Flutter 客户端本地化完成，从源头杜绝密钥与配置原文泄漏。
