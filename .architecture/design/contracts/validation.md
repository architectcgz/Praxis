---
id: contract-validation
layer: contract
access: read-only
covers: [REQ-CHAN-01, REQ-CHAN-03, REQ-EXEC-01, REQ-MODEL-01, REQ-TOOL-01, REQ-TOOL-02, REQ-HIST-02]
depends: [contract-error-protocol]
read_when: 任意新增渠道入站、配置文件、持久化数据、外部接口响应、模型输出或路径/网络安全校验前必读。
---

# 校验分层与职责边界契约（`validation`）

本契约将 `code-style.md` 的“边界一次校验，内部直接消费可信数据”落细为全仓唯一校验归属表，明确 **6 处不可信边界（`B1..B6`）** 的唯一校验归属与严禁重复校验的内部可信区。

---

## 1. 适用边界与核心不变量

1. **六处不可信边界，各自校验一次**：入参清洗、规范化与静态结构校验仅在对应边界完成**一次**；进入内部调用链后按可信数据原样消费，禁止下游层层 `Trim`、重复判空或重复正则检查。
2. **禁止校验内部字面量与内部构造产物**：完全由后端常量或可信逻辑构造的结构体、工具 Schema 与事件对象，严禁在运行热路径中重复校验。
3. **解析产物直接传递复用**：工具 JSON 参数、配置结构体、Cron 表达式、技能 frontmatter 在准备或加载边界完成结构化解析后，直接传递强类型产物至执行阶段，禁止丢弃并二次解析原文。
4. **静态校验与运行期动态前置分离**：静态格式合法性守在 `B1..B6`；依赖运行期状态的条件（如房间忙闲、群跳数是否超限、审批是否仍待决、上下文是否超窗、QQ 被动锚点是否过期）由持有对应状态的模块检查。
5. **错误统一走 `contract-error-protocol`**：所有边界校验失败均返回结构化 `*core.AppError`，不泄露原始密钥、未脱敏系统错误或敏感原文。

---

## 2. 六大不可信边界校验归属矩阵（`B1..B6`）

| 编号 | 不可信边界 | 唯一归属模块 | 负责校验与规范化的内容 | 错误归属 |
| --- | --- | --- | --- | --- |
| **B1** | **外部消息渠道与 CLI 入站边界** | `internal/channel/{telegram,qq,console}` + `internal/daemon` + `backend/main.go` | 1. Telegram `getUpdates` 与 QQ 网关事件合法性、512-ID 消息幂等去重、忽略自身发出的消息、有效 UTF-8 与长度保护、解析 `SenderName`/`SenderIsBot`/`AddressedToMe`（`@bot_username`、`/cmd@bot_username`、reply-to-me）；<br>2. 分渠道主人白名单验证（`tg_owner_id`、`qq_owner_openid` 与 `room_bindings.owner_member_id`）、一次性 `/bind` 配对码、Telegram 一步 `/bindgroup`（含 `telegram.allowedGroupIds` 静态白名单）与 QQ 绑定码校验；<br>3. 严禁 `SenderIsBot` 消息触发 `/` 控制或 `/y` `/n` 审批；规范化剥离指向本机器人的 `@bot_username` 与 QQ `<@!...>` 标签（保留对其他机器人的 `@` 点名）；<br>4. 斜杠控制与显式 `/y` `/n`（含可选短码）词法解析与参数校验；CLI 各子命令独立 `FlagSet` 参数校验。 | `ErrInvalid` / `ErrPermission` / `ErrNotFound` |
| **B2** | **本地配置、人设与技能文件边界** | `internal/config` + `internal/skill` | 1. `config.yaml` YAML 语法与消费字段校验（宽容忽略未知字段）、`secrets.env` 权限与 `${VAR}` 占位符解析（优先取 `secrets.env`，回退进程环境变量，未定义展开为空串 `""` 并在必填凭据校验处报错）；<br>2. 模型目录协议枚举、自定义 `baseUrl` 格式、正数上下文窗口、`ModelCapabilities` 合法值、Telegram 单机器人配置（`botToken` 非空、`groupMaxBotHops` 范围 `0..20`、`apiBaseUrl` 合法）、QQ 单机器人配置（`appId`/`clientSecret` 非空、`markdown: auto|on|off`）、代理模式、主动关怀时段与双冷却正数校验；<br>3. `agents/<id>/AGENT.md` YAML frontmatter（名称、别名、模型引用、工具/MCP/技能绑定规则）；<br>4. `SKILL.md` frontmatter（`name` 匹配 `^[a-z0-9][a-z0-9-]{0,63}$` 且与目录名一致、`description <= 256` 字符、正文 `<= 64 KiB`、工作区技能仅在显式受信任工作区白名单启用）。 | `ErrConfig` / `ErrInvalid` |
| **B3** | **磁盘持久化反序列化边界** | `internal/storage/{transcript,sqlite}` + `internal/memory` | 1. SQLite `praxis.db` 打开、WAL 模式、`schema_migrations` 顺序迁移核验、`room_bindings(channel_type, external_chat_id)` 主键与活跃定时任务部分唯一索引完整性；<br>2. JSONL 普通文件检查（拒符号链接）、O(1) 尾行完整性检查与半行备份截断、首行 `meta` 且 `v == 2` 核验、向前兼容解码（忽略未知字段）与必填字段校验；<br>3. 记忆文件名/slug 合法性（拒路径分隔符、穿越与 Windows 保留名）与普通文件检查。 | `ErrStorage` / `ErrConflict` / `ErrInvalid` |
| **B4** | **外部模型、MCP 与网页 HTTP 响应边界** | `internal/provider` + `internal/mcp` + `internal/tools/web` | 1. LLM 请求前协议前提核验、HTTP 状态码与 `Content-Type` 检查、单响应与单帧体积上限（8 MiB）、SSE/JSON 容错解码（如 `stop`+`tool_calls` 归一、非连续工具索引）、空内容块判 `contract_violation`、流式工具参数 `strings.Builder` 拼接、错误脱敏与可重试分类；<br>2. MCP 远端工具清单 Schema 检查与工具名合法化、调用结果体积与错误脱敏；<br>3. `web_fetch` 响应体大小上限、字符集与二进制内容拒收、HTML 文本提取清洗。 | `ErrUpstream` / `ErrInvalid` |
| **B5** | **模型生成业务输出边界** | `internal/toolexec` + `internal/tools` + `internal/mcp` + `internal/approval` + `internal/engine` | 1. `toolexec` 核验调用工具存在于当前 Run 冻结的 `ToolSet`（零越权）；<br>2. 各内置工具与 MCP `remoteTool.Prepare` 在准备阶段将模型原始 JSON 解析为强类型结构（MCP 强制校验为 JSON 对象 `map[string]any`，空串视作 `{}`，拒绝数组/标量/`null`），`schedule_create` 在 `Prepare` 完成 Cron/时间/时区校验，`load_skill` 校验名称位于当前 Agent 绑定技能集合；<br>3. `approval` 风险审核校验模型输出 JSON 裁决枚举（`safe`/`dangerous`/`uncertain`）与理由长度上限。 | `ErrInvalid` / `ErrPermission` / `ErrUpstream` |
| **B6** | **真实 OS 文件系统与网络 SSRF 副作用边界** | `internal/platform` + `internal/toolcore`（`PathGuard`）+ `internal/tools/web` | 1. **`PathGuard` 文件边界**：紧贴真实文件读写/编辑/列目录/检索前解析真实路径并实检符号链接，默认拒绝访问整个数据根目录以及 `~/.ssh/**`、`~/.aws/**`、`**/.env*` 等敏感凭据路径，仅对当前 Agent 绑定的 `skillDir` 与 `<DataRoot>/tmp/tool-output/` 开放受控只读放行（严禁 `strings.HasPrefix`，一律用 `filepath.Rel` 核验子树包含）；<br>2. **代理兼容的 SSRF 网络边界**：`web_fetch` 在 `Prepare`/发包前与**每一次** `CheckRedirect` 跳转校验目标主机及解析 IP 不属于回环、RFC1918 私网、链路本地、IPv6 ULA 或云元数据网段；仅在直连（非代理）传输启用 `DialContext` 解析 IP 钉扎，避免误伤本机 `127.0.0.1` HTTP 代理。 | `ErrPermission` / `ErrInvalid` |

---

## 3. 动态业务前置条件归属（非静态格式校验）

| 模块 | 动态业务约束 | 典型错误 |
| --- | --- | --- |
| `internal/daemon` | 群房间是否已绑定或命中 `allowedGroupIds`、`/bindgroup` 绑定码是否过期、每群 `botHopsSinceHuman` 是否超过 `groupMaxBotHops`、待审批提示是否已送达（屏障检查） | `ErrNotFound` / `ErrPermission` / `ErrConflict` |
| `internal/engine` | 房间是否关闭中、`ask_agent` 目标辅助人设是否存在且禁止递归 | `ErrConflict` / `ErrPermission` / `ErrExecution` |
| `internal/approval` | 审批单是否仍待决、是否匹配 `(roomID, agentID, callID)` 或短码、是否已达 5 分钟超时 | `ErrNotFound` / `ErrConflict` / `ErrExecution(approval_timeout)` |
| `internal/context` | 活跃窗口是否达到触发压缩阈值、压缩后是否真实缩小体积、必留内容是否超出模型窗口 | `ErrExecution(resource_limit)` |
| `internal/proactive` | 当前时间是否处于免打扰时段、是否同时满足用户静默与上次关怀双冷却、日计数是否达上限、过期 `once` 是否超 `missedOnceTTLMinutes` | 静默跳过（非错误） |

---

## 4. 严禁重复校验的内部可信区

- **`internal/modelcall`**：零业务参数校验（不重验模型目录、不做上下文预算、不重检工具定义），专注纯净单次调用、计时与退避重试。
- **`internal/engine` 内部流转**：信任已通过 `B1`/`B2`/`B3` 的 `RoomID`、`AgentDefinition`、`config.Snapshot` 与已冻结 `ToolSet`，不在每轮热路径重复裁剪字符串或重验静态配置。
- **`internal/tools` 执行函数 `Execute`**：直接使用 `Prepare` 阶段冻结产出的强类型 `Input`，禁止丢弃已解析参数重新解析原始 JSON。
- **`internal/storage` 写路径**：仅保证磁盘物理完整与 SQLite 约束，不承担主人权限、群跳数护栏或审批策略判断。
