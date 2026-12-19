# Praxis

**Praxis** 是面向个人的 **7x24 长驻在线 AI 伴侣与多 Agent 协作工作台**。纯 Go（`CGO_ENABLED=0`）单文件常驻程序，可部署在个人电脑、NAS 或云服务器上，通过 **1 至 5 个 QQ 官方机器人**（WebSocket 长连接，无需公网 IP/域名）提供：

- **私聊长期伴侣（C2C）**：流式回复（自动探测 Markdown 能力并平滑降级）、长期可读个人档案与纯 Go 中文检索笔记、默认开启的免打扰双冷却主动关怀、以及隔离运行的定时任务。
- **QQ 群多 Agent 协作房间**：将多位独立人设与模型的 Agent 绑定至同一 QQ 群房间（支持多机器人独立真实头像，或单机器人多角色署名兜底），支持自然轮流讨论、内部总线接力、主人随时抢占，且结构性隔离私聊个人隐私。
- **渐进式 `SKILL.md` 与 7x24 弹性 `MCP`**：兼容全模型厂商与中转站的按需技能加载（`load_skill`）、后台自动退避重连的外部 MCP 服务、精简内置工具与受控敏感路径守卫（`PathGuard`）。
- **官方与中转/国产大模型兼容及可分析轨迹**：支持 OpenAI Chat / OpenAI Responses / Anthropic 官方接口与第三方中转/国产思考模型（`reasoning_content`），本地落盘人类可读且可用 `jq` 直接分析的 `v:2` JSONL 对话轨迹。

- 架构索引：[`.architecture/INDEX.md`](.architecture/INDEX.md)
- 目标目录映射：[`.architecture/directory.md`](.architecture/directory.md)

## 构建与检查

```sh
cd backend
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/praxis.exe .
go vet ./...
```

交叉编译 Linux 服务器单文件（无 CGO）：

```sh
cd backend
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/praxis-linux-amd64 .
```

## CLI 子命令

- `praxis init [--data-dir PATH]`：初始化数据目录并生成默认 `config.yaml`、`secrets.env` 与 `agents/primary/AGENT.md`
- `praxis doctor [--data-dir PATH]`：核验配置语法、`${VAR}` 密钥变量、人设、技能与数据库健康状态
- `praxis serve [--data-dir PATH]`：以常驻守护模式运行（接入 QQ 机器人池、定时调度、主动关怀与 MCP 监督器）
- `praxis chat [--data-dir PATH]`：以本地终端交互通道启动，便于离线或首次配置验证
- `praxis status [--data-dir PATH]`：查看当前实例运行状态、已绑定房间与定时任务概况

## 快速上手

### 1. 初始化数据目录（默认 `~/.praxis`）

```sh
./bin/praxis init
```

数据目录核心结构：

```text
~/.praxis/
├── config.yaml                 # 单一可读主配置（模型、QQ 机器人池、主动关怀、审批、MCP）
├── secrets.env                 # 本地密钥 KEY=VAL（权限 0600，供 config.yaml 通过 ${VAR} 引用）
├── agents/<id>/AGENT.md        # 多 Agent 人设与能力绑定（model / tools / mcp / skills）
├── skills/<name>/SKILL.md      # 全局渐进式技能包（支持 scripts/ 与 references/）
├── memory/                     # 作用域隔离的本地 Markdown 记忆（profile.md 仅私聊可见）
├── transcripts/                # v:2 可分析 JSONL 轨迹（c2c/、rooms/、jobs/）
└── praxis.db                   # SQLite 运行态元数据（自动顺序迁移）
```

### 2. 配置密钥与大模型（支持官方、中转与国产模型）

编辑 `~/.praxis/secrets.env`（仅本人可读 `0600`）：

```dotenv
DEEPSEEK_API_KEY=sk-your-deepseek-key
ANTHROPIC_API_KEY=sk-ant-your-key
QQ_BOT_MAIN_SECRET=your-main-bot-secret
QQ_BOT_ARCH_SECRET=your-architect-bot-secret
QQ_BOT_CODER_SECRET=your-coder-bot-secret
```

编辑 `~/.praxis/config.yaml`：

```yaml
defaultModel: deepseek/deepseek-chat
reviewModel: deepseek/deepseek-chat

network:
  proxyMode: environment        # environment | direct | explicit
  proxyUrl: ""

providers:
  deepseek:
    protocol: openai_chat
    baseUrl: https://api.deepseek.com
    apiKey: ${DEEPSEEK_API_KEY}
  anthropic:
    protocol: anthropic
    baseUrl: https://api.anthropic.com
    apiKey: ${ANTHROPIC_API_KEY}

models:
  deepseek/deepseek-chat:
    contextWindow: 65536
    maxOutputTokens: 8192
    capabilities:
      maxTokensField: max_tokens
      reasoningFormat: none
      sendStreamIncludeUsage: true
  deepseek/deepseek-reasoner:
    contextWindow: 65536
    maxOutputTokens: 8192
    capabilities:
      maxTokensField: max_tokens
      reasoningFormat: reasoning_content
  anthropic/claude-sonnet:
    contextWindow: 200000
    maxOutputTokens: 8192
    capabilities:
      promptCache: true
      thinkingMode: adaptive

approval:
  mode: ask                     # ask | auto | bypass
  timeoutSeconds: 300
  allowShellPrefixes:
    - "git status"
    - "go vet"

proactive:
  timezone: Asia/Shanghai
  missedOnceTtlMinutes: 30
  heartbeat:
    enabled: true               # 默认开启，带双冷却与免打扰保护
    intervalMinutes: 60
    minIdleMinutes: 180
    cooldownMinutes: 180
    quietHours: "23:00-08:30"
    maxPerDay: 3
```

### 3. 配置 1 至 5 个 QQ 官方机器人与 `/bindroom` 多 Agent 群协作

在 `config.yaml` 中配置 `channels.qq`（支持 1 个机器人单机兜底，或 2 至 5 个机器人各自独立真头像）：

```yaml
channels:
  qq:
    enabled: true
    stream: true
    markdown: auto              # auto | on | off（自动探测平台权限并缓存降级）
    debounceMs: 1200
    allowProactiveFallback: false
    bots:
      - id: main
        appId: "102000001"
        clientSecret: ${QQ_BOT_MAIN_SECRET}
        agentId: primary
        isPrimary: true
      - id: architect
        appId: "102000002"
        clientSecret: ${QQ_BOT_ARCH_SECRET}
        agentId: architect
      - id: coder
        appId: "102000003"
        clientSecret: ${QQ_BOT_CODER_SECRET}
        agentId: coder
```

绑定流程：
1. 启动 `./bin/praxis serve`。首次运行未绑定主人时，日志会打印 6 位一次性私聊配对码；在 QQ 私聊中向主机器人发送 `/bind <配对码>` 完成主人绑定。
2. 创建并绑定多 Agent 群房间：
   - 在 QQ 私聊（或 `praxis chat`）发送 `/bindroom dev` 创建名为 `dev` 的群房间并获取 10 分钟有效的 6 位绑定码；
   - 将机器人拉入你的专属 QQ 群，在群里发送一条同时 `@` 各机器人的消息：`@阿策 @小码 /bindroom dev <绑定码>`（也可逐个 `@` 绑定）；
   - 此后在群内 `@阿策 @小码 评审这个缓存方案` 即可触发多 Agent 自然轮流协作，且各自使用对应机器人真实头像回复；仅配置 1 个机器人时则自动以 `【角色名】` 署名协作。

### 4. 配置人设（`AGENT.md`）、技能（`SKILL.md`）与 `MCP`

- **Agent 人设**（`~/.praxis/agents/<id>/AGENT.md`）：
  ```markdown
  ---
  name: 阿策
  aliases: [architect, 架构师]
  model: anthropic/claude-sonnet
  tools:
    allow: [read_file, list_dir, search_files, web_fetch, memory_read, memory_write, memory_search]
  mcp:
    servers: [github]
  skills:
    mode: allowlist
    include: [arch-review]
  ---
  你是一位务实克制的软件架构师，擅长权衡边界、依赖与并发模型。
  ```
- **渐进式技能包**（`~/.praxis/skills/<name>/SKILL.md`）：
  ```markdown
  ---
  name: arch-review
  description: "检查模块依赖环、锁边界与错误脱敏契约"
  requires_mcp: []
  ---
  按以下清单逐步审阅目标模块，必要时读取 `{skill_dir}/references/checklist.md`。
  ```
  - 首轮仅在静态系统提示词前缀注入单行目录（保护 Prompt Cache），Agent 通过只读 `load_skill` 按需实时读盘加载完整正文（编辑 `SKILL.md` 无需重启），且 `SKILL.md` 绝不会提升工具或审批权限。
- **7x24 弹性 `MCP`**（在 `config.yaml` 中配置 `mcp.servers`）：
  ```yaml
  mcp:
    servers:
      - name: github
        transport: stdio        # stdio | http
        exec: npx
        args: ["-y", "@modelcontextprotocol/server-github"]
        allowTools: ["get_*", "list_*", "search_*"]
        trustReadOnly: false
  ```
  - 启动不因离线 MCP 卡住守护进程，每个服务独立后台退避重连，支持 `/mcp` 查看状态与手动重连。

## 斜杠控制指令

所有控制指令均走快路径即时响应（群聊下需先 `@` 机器人）：

| 指令 | 说明 |
| --- | --- |
| `/y [短码]` | 显式批准当前挂起的高危工具操作（群聊需 `@我 /y`；同 `/approve`） |
| `/n [短码]` | 显式拒绝当前挂起的高危工具操作（超时 5 分钟自动拒绝；同 `/deny`） |
| `/bindroom <别名> [绑定码]` | 私聊/终端生成群绑定码，或在 QQ 群内将机器人绑定至逻辑协作房间 |
| `/reload` | 原子热重载 `config.yaml`、人设 `AGENT.md`、`skills/`、主动策略与 MCP（不断开 QQ 长连接） |
| `/mcp [reconnect <名称>]` | 查看所有 MCP 服务器连接状态、工具数量或立即触发重连 |
| `/skills` | 查看当前 Agent 可用技能目录及因依赖缺失隐藏的技能状态 |
| `/memory` | 查看当前房间作用域记忆概况与档案体积预算占用 |
| `/schedules [delete <名称>]` | 查看或取消持久化定时提醒与周期任务 |
| `/compact [关注点]` | 手动触发预压缩记忆提炼与当前房间上下文摘要压缩 |
| `/model [provider/model [推理档位]]` | 查看或切换当前房间的活跃模型与推理深度 |
| `/mode [ask\|auto\|bypass]` | 查看或切换当前房间的交互审批策略 |
| `/cd [路径]` | 查看或切换当前房间的默认工作目录 |
| `/new` | 执行记忆提炼并开启新的对话段文件（长期记忆保持不变） |
| `/stop` | 立即中止当前任务、清空防抖缓冲、取消群聊排队接力与挂起审批 |
| `/status` | 查看在线机器人、房间状态、活跃模型、目录与全量用量统计 |
| `/help` | 显示全部可用斜杠控制指令 |
