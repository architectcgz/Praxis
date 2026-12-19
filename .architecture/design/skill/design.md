---
id: design-skill
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02]
depends: [contract-error-protocol, contract-validation, design-core, design-platform, design-toolcore]
read_when: 修改 SKILL.md 三级扫描覆盖、前缀缓存稳定技能目录生成、load_skill 只读工具或 Agent 技能绑定时读取。
---

# 渐进式技能包（`skill`）设计

## 1. 职责与非职责

- **负责**：
  - 按优先级 `workspace（仅显式受信任工作区） > agent（~/.praxis/agents/<id>/skills/） > global（~/.praxis/skills/）` 扫描并解析所有合法 `SKILL.md` 技能包（含可选 `scripts/`、`references/`、`assets/` 清单）。
  - 按 `core.AgentSpec.SkillBinding`（`mode: all|allowlist|none`、`include`、`exclude`）以及 `requires_mcp` 连通性，为每个 Agent 计算可见技能视图，生成**按名称确定性排序的单行目录块**置于系统提示词静态前缀区域，保障跨回合 Prompt Cache 100% 命中。
  - 提供普通只读免审批工具 `load_skill`：仅当该 Agent 至少有 1 个绑定技能时自动加入其工具集；调用时实时读盘返回 `{name, skillDir, instructions, files}` 作为标准 `tool_result` 追加在消息尾部（修改 `SKILL.md` 无需重启且不破坏前缀缓存）。
  - 向 `toolcore.PathGuard` 输出当前 Agent 已绑定技能的真实根目录列表，用于精确放行 `read_file` 查阅 `references/` 与 `assets/`。
- **不负责**：
  - 不使用任何厂商专有协议延迟加载特性（全面兼容官方与第三方中转/国产模型）。
  - 不授予任何额外工具权限或跳过审批（`SKILL.md` 中 `allowed_tools` 仅为提示信息，绝不扩权；运行 `scripts/*` 必须经由 `shell` 接受正常审批）。

## 2. 对外接口

### 构造与装配依赖

- `NewCatalog(globalSkillsDir, agentsDir string, trustedWorkspaces []string) *Catalog`
  - 注入全局技能目录、Agent 根目录与配置显式信任的工作区白名单（默认空，防未信任代码仓库注入恶意 `SKILL.md`）。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Catalog` | `Reload() ([]SkillDiagnostic, error)` | 重新扫描全局与各 Agent 私有技能目录，校验 frontmatter 并原子刷新内存目录，返回问题诊断供 `/skills` 展示 |
| `Catalog` | `ResolveForAgent(agent core.AgentSpec, workDir string, connectedMCPs map[string]bool) AgentSkills` | 按三级优先级、绑定策略与 `requires_mcp` 过滤，产出确定性按名称排序的不可变 `AgentSkills` 视图 |
| `AgentSkills` | `RenderCatalogSection() string` | 渲染置于系统提示词静态前缀的精简目录（每项 `- <name>: <description>`，约 30 tokens） |
| `AgentSkills` | `AllowedDirs() []string` | 返回该 Agent 已绑定技能的规范真实目录清单，供 `PathGuard` 授予只读放行 |
| `AgentSkills` | `LoadFresh(name string) (LoadedSkill, error)` | 校验 `name` 位于本视图绑定集合，实时读取磁盘 `SKILL.md` 正文与附带文件相对路径清单 |
| `skill` | `NewLoadSkillTool() toolcore.Tool` | 构造普通 `ReadOnly` 免审批 `load_skill` 工具，从 `toolcore.Environment` 读取当前 Run 的 `AgentSkills` |

## 3. 依赖契约

- 消费的下层端口：`backend/core`、`backend/internal/platform`、`backend/internal/toolcore`、`gopkg.in/yaml.v3`。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B2 `SKILL.md` 校验与 B5 `load_skill` 参数校验）。

## 4. 核心数据结构与状态不变量

- **`SKILL.md` Frontmatter 规范**（兼容开放生态，宽容忽略未知 YAML 键）：
  - `name`：必填，匹配 `^[a-z0-9][a-z0-9-]{0,63}$` 且必须严格等于其所在目录名；
  - `description`：必填，非空且不超过 256 字符（进入静态目录提示）；
  - `requires_mcp`：可选字符串列表；若任一声明 MCP 未绑定或未连接，自动从该 Agent 目录隐藏并在 `/skills` 标明原因；
  - `allowed_tools`：可选建议列表，**绝不参与权限放行或审批豁免**；
  - Markdown 正文上限 `64 KiB`。
- **三级安全边界不变量**：
  - 工作区技能（`<workDir>/.praxis/skills/`）默认关闭，仅当 `workDir` 位于 `trustedSkillWorkspaces` 白名单内才扫描；
  - `SKILL.md` 及附带文件读取严格经过符号链接与目录 containment 检查，防止通过技能目录逃逸读取宿主密钥。

## 5. 关键流程与并发/异常边界

- **三层渐进披露流程**：
  1. **层 1（静态前缀）**：`AGENT.md` 紧接 `AgentSkills.RenderCatalogSection()`，位于动态记忆/时间/房间块之前，跨回合字节完全一致命中 Prompt Cache；
  2. **层 2（`load_skill`）**：模型按需调用 `load_skill({"name":"..."})` -> `Prepare` 校验名称在绑定集合 -> `Execute` 实时读盘返回正文与 `files` 列表 -> 以普通 `tool_result` 落盘并写入 `trace(event="skill_loaded")`；
  3. **层 3（附件与脚本）**：模型经 `read_file` 查阅 `{skillDir}/references/*`（由 `PathGuard` 只读放行），经 `shell` 运行 `{skillDir}/scripts/*`（走正常审批门控）。
- **并发与锁边界**：`Catalog` 内部通过不可变映射快照 + 读锁/原子指针支持热重载与多房间并发查询；单次 Run 持有的 `AgentSkills` 冻结不变。
- **失败与取消边界**：单个损坏 `SKILL.md` 记入诊断列表并在 `/skills` 告警，不拖垮其他合法技能或守护启动；调用未绑定技能返回 `ErrPermission(tool_not_allowed)`。

## 6. 代码落点

- 根路径：`backend/internal/skill/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（普通系统目录 + 只读 `load_skill` 工具，零专有协议技巧）**：在 Anthropic、OpenAI 官方及 DeepSeek/Qwen/GLM/各类第三方中转站上 100% 行为一致，同时天然记录在 `v:2` JSONL 中便于复盘技能触发效果。
- **取舍 2（目录静态前置、正文实时读盘追加尾部）**：兼顾高 Prompt Cache 命中率与“改完 `SKILL.md` 立刻生效免重启”的日常体验。
