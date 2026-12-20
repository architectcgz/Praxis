# Praxis

**Praxis** 是面向个人的 **7x24 长驻在线 AI 伴侣与工作助手**。纯 Go（`CGO_ENABLED=0`）单文件常驻程序，遵循 **“1 个进程 = 1 个独立自主的 Agent（`--data-dir`）”** 原则，可部署在个人电脑、NAS 或云服务器上，无需公网 IP、域名或 Webhook，即可同时接入 **Telegram 机器人**（纯标准库 `getUpdates` 长轮询）与 **QQ 官方单机器人**（WebSocket 长连接），或使用本地终端调试通道：

- **私聊长期伴侣（Telegram / QQ）**：双向流式回复（Telegram 私聊与群聊均支持 `editMessageText` 原地刷新；QQ 私聊自动探测 `markdown: auto` 并平滑降级）、长期可读个人档案与纯 Go 中文检索笔记、默认开启的免打扰双冷却主动关怀，以及隔离运行的定时任务。
- **多进程 Telegram 群协作**：为每位 Agent 启动独立 `--data-dir` 进程与独立 Telegram Bot Token 并拉入同一个 Telegram 群，借助 `@BotFather` 原生 **Bot-to-Bot Communication Mode** 与关闭 **Group Privacy** 像真实团队成员一样自然互见互 `@`；群内未点名消息自动被动旁听落盘（零模型消耗），被点名时自带完整前情；内置人类优先防循环护栏（`groupMaxBotHops`，默认 `5`）、`[PASS]` 静默退出与同伴机器人禁控安全边界，且结构性隔离主人私聊隐私。
- **渐进式 `SKILL.md` 与 7x24 弹性 `MCP`**：兼容全模型厂商与中转站的按需技能加载（`load_skill`）、后台自动退避重连的外部 MCP 服务、精简内置工具与受控敏感路径守卫（`PathGuard`）。
- **官方与中转/国产大模型兼容及可分析轨迹**：支持 OpenAI Chat / OpenAI Responses / Anthropic 官方接口与第三方中转/国产思考模型（`reasoning_content`），本地落盘人类可读且可用 `jq` 直接分析的 `v:2` JSONL 对话与群旁听轨迹。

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

- `praxis init [--data-dir PATH]`：初始化数据目录并生成默认 `config.yaml`、`secrets.env`、`agents/primary/AGENT.md` 与 `memory/profile.md`
- `praxis doctor [--data-dir PATH]`：核验配置语法、`${VAR}` 密钥变量、Telegram/QQ 渠道配置、人设、技能与数据库健康状态
- `praxis serve [--data-dir PATH] [--console]`：以常驻守护模式运行（并发启动已启用的 Telegram 和/或 QQ 通道，均未启用或指定 `--console` 时进入本地终端）
- `praxis chat [--data-dir PATH] [--group ALIAS]`：以本地终端交互通道启动，便于离线或首次配置验证
- `praxis status [--data-dir PATH]`：查看当前实例锁状态、已启用渠道、绑定房间与定时任务概况

## 快速上手

### 1. 初始化数据目录（默认 `~/.praxis`）

```sh
./bin/praxis init
```

数据目录核心结构（每个独立 Agent 进程通过 `--data-dir` 拥有完全独立的数据目录）：

```text
~/.praxis/
├── config.yaml                 # 单一可读主配置（模型、Telegram、QQ、主动关怀、审批、代理、MCP）
├── secrets.env                 # 本地密钥 KEY=VAL（权限 0600，供 config.yaml 通过 ${VAR} 引用）
├── agents/primary/AGENT.md     # 本进程主 Agent 人设与能力绑定（可额外放辅助 AGENT.md 供 ask_agent 咨询）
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
TELEGRAM_BOT_TOKEN=123456789:AAYourTelegramBotToken
QQ_APP_ID=102000001
QQ_CLIENT_SECRET=your-qq-bot-client-secret
```

编辑 `~/.praxis/config.yaml`：

```yaml
workDir: ""
defaultModel: deepseek/deepseek-chat

proxy:
  mode: environment             # environment | direct | explicit（模型、Telegram 长轮询、QQ 与 web_fetch 共用）
  url: ""

providers:
  - id: deepseek
    name: DeepSeek
    protocol: openai_chat       # openai_chat | openai_responses | anthropic
    baseUrl: https://api.deepseek.com
    apiKey: ${DEEPSEEK_API_KEY}
    capabilities:
      maxTokensField: max_tokens
      streamIncludeUsage: true
      reasoningFormat: none
    models:
      - id: deepseek-chat
        name: DeepSeek Chat
        contextWindow: 65536
        maxOutputTokens: 8192
      - id: deepseek-reasoner
        name: DeepSeek Reasoner
        contextWindow: 65536
        maxOutputTokens: 8192
        capabilities:
          reasoningFormat: reasoning_content
  - id: anthropic
    name: Anthropic
    protocol: anthropic
    baseUrl: https://api.anthropic.com
    apiKey: ${ANTHROPIC_API_KEY}
    capabilities:
      promptCache: true
      thinkingMode: adaptive
    models:
      - id: claude-sonnet
        name: Claude Sonnet
        contextWindow: 200000
        maxOutputTokens: 8192

approval:
  mode: ask                     # ask | auto | bypass
  timeoutSeconds: 300
  allowlist:
    - "git status"
    - "go vet"
  reviewModel: deepseek/deepseek-chat

proactive:
  timezone: Asia/Shanghai
  missedOnceTTLMinutes: 30
  defaultSchedulePolicy: readonly
  heartbeat:
    enabled: true               # 默认开启，带双冷却与免打扰保护
    intervalMinutes: 60
    minIdleMinutes: 180
    cooldownMinutes: 180
    quietHours: "23:00-08:30"
    maxPerDay: 3
```

### 3. 配置 Telegram 通道（单 Bot 私聊与多进程群协作）

#### 3.1 在 `@BotFather` 创建并配置机器人

1. 在 Telegram 向 `@BotFather` 发送 `/newbot`，按提示设定名称与用户名（例如 `arch_praxis_bot`），保存生成的 Bot Token。
2. 如需让机器人在群聊中参与协作与旁听完整上下文，在 `@BotFather` 为每个参与群聊的机器人完成以下两项设置：
   - **关闭 Group Privacy**：发送 `/setprivacy` -> 选择目标机器人 -> 选择 `Disable`（允许机器人接收群内非 `@` 普通消息用于被动旁听）。
   - **开启 Bot-to-Bot Communication Mode**：发送 `/mybots` -> 选择目标机器人 -> `Bot Settings` -> 开启 **Bot-to-Bot Communication**（允许同群多个独立机器人互相看到彼此发言并互相 `@` 接力）。

#### 3.2 在 `config.yaml` 中启用 `telegram`

```yaml
telegram:
  enabled: true
  botToken: ${TELEGRAM_BOT_TOKEN}
  ownerUserId: ""               # 可选；留空则首次启动通过私聊 /bind <配对码> 自动绑定
  allowedGroupIds: []           # 可选；静态允许的群 chat ID（如 "-1001234567890"），首条消息自动绑定
  stream: true                  # 私聊与群聊均启用 editMessageText 流式原地刷新（上限 4000 字符）
  streamIntervalMs: 600
  debounceMs: 800
  groupMaxBotHops: 5            # 人类优先防循环跳数上限（任何人类消息清零）
  apiBaseUrl: https://api.telegram.org
```

#### 3.3 主人配对与一步绑群

1. 启动 `./bin/praxis serve`。若未设置 `ownerUserId`，启动日志会打印 6 位一次性配对码；在 Telegram 私聊向机器人发送 `/bind <配对码>` 完成主人绑定（持久化至 `daemon_state.tg_owner_id`）。
2. 将机器人拉入目标 Telegram 群，由主人直接在群内发送 `/bindgroup dev` 即可一步完成群绑定（也可提前将群 ID 写入 `telegram.allowedGroupIds` 自动绑定）。

#### 3.4 多进程多 Agent 群协作（1 进程 = 1 Agent）

为每位 Agent 分别初始化独立数据目录，配置各自的 `TELEGRAM_BOT_TOKEN`、`agents/primary/AGENT.md`（人设、别名与模型），并分别启动常驻进程：

```sh
./bin/praxis init --data-dir ~/.praxis-arch
./bin/praxis init --data-dir ~/.praxis-coder

# 分别编辑 ~/.praxis-arch/{config.yaml,secrets.env,agents/primary/AGENT.md}
# 与 ~/.praxis-coder/{config.yaml,secrets.env,agents/primary/AGENT.md} 后启动：
./bin/praxis serve --data-dir ~/.praxis-arch
./bin/praxis serve --data-dir ~/.praxis-coder
```

将两个机器人拉入同一个 Telegram 群并各自完成 `/bindgroup` 后：
- **被动旁听**：群内未点名某机器人的消息自动记录进其本地群轨迹（`OriginGroupObserve`），不消耗模型调用；稍后被 `@`、被回复或直呼人设名/别名时即具备完整前情。
- **自然接力与防循环**：机器人回复中可 `@同伴用户名` 交接讨论；不需要补充时输出 `[PASS]` 静默不刷屏；每群连续机器人跳数达到 `groupMaxBotHops`（默认 `5`）时最后一跳自动收口不再继续 `@`，超出后转为仅旁听，直到群内人类再次发言清零计数。
- **严格安全边界**：同伴机器人严禁触发 `/` 斜杠控制或 `/y`/`/n` 审批；群聊房间无法读取任何主人私聊档案或私有笔记。

### 4. 配置单机器人 QQ 官方通道（可与 Telegram 同时启用）

在 `config.yaml` 中启用单机器人 `qq`（可独立运行，也可与 `telegram` 在同一进程并发运行）：

```yaml
qq:
  enabled: true
  appId: ${QQ_APP_ID}
  clientSecret: ${QQ_CLIENT_SECRET}
  ownerOpenId: ""               # 可选；留空则首次启动通过 QQ 私聊 /bind <配对码> 绑定
  sandbox: false
  stream: true                  # C2C 私聊流式回复（上限 1800 字符）
  markdown: auto                # auto | on | off（自动探测平台权限并缓存降级）
  streamIntervalMs: 400
  debounceMs: 1200
```

绑定流程：
1. 私聊绑定主人：启动 `./bin/praxis serve` 后，在 QQ 私聊发送 `/bind <配对码>`（持久化至 `daemon_state.qq_owner_openid`）。
2. QQ 群绑定：在 QQ 私聊（或 `praxis chat`）发送 `/bindgroup dev` 获取 10 分钟有效的 6 位绑定码，再在目标 QQ 群中 `@机器人 /bindgroup <绑定码>` 完成群绑定与群内主人身份锁定。

### 5. 配置人设（`AGENT.md`）、技能（`SKILL.md`）与 `MCP`

- **主 Agent 人设**（`<DataRoot>/agents/primary/AGENT.md`）：
  ```markdown
  ---
  name: 阿策
  aliases: [architect, 架构师]
  model: anthropic/claude-sonnet
  tools:
    allow: [read_file, list_dir, search_files, web_fetch, memory_read, memory_write, memory_search]
  mcpServers: [github]
  skills:
    mode: allowlist
    include: [arch-review]
  ---
  你是一位务实克制的软件架构师，擅长权衡边界、依赖与并发模型。
  ```
  - 可在同一数据目录额外放置本地辅助人设 `agents/<id>/AGENT.md`，供主 Agent 通过内置只读工具 `ask_agent` 在独立内存上下文中同步获取第二意见。
- **渐进式技能包**（`<DataRoot>/skills/<name>/SKILL.md`）：
  ```markdown
  ---
  name: arch-review
  description: "检查模块依赖环、锁边界与错误脱敏契约"
  requires_mcp: []
  ---
  按以下清单逐步审阅目标模块，必要时读取 `{skill_dir}/references/checklist.md`。
  ```
  - 首轮仅在静态系统提示词前缀注入单行目录（保护 Prompt Cache），Agent 通过只读 `load_skill` 按需实时读盘加载完整正文（编辑 `SKILL.md` 无需重启），且 `SKILL.md` 绝不会提升工具或审批权限。
- **7x24 弹性 `MCP`**（在 `config.yaml` 中配置 `mcpServers`）：
  ```yaml
  mcpServers:
    github:
      transport: stdio          # stdio | streamable_http
      executable: npx
      args: ["-y", "@modelcontextprotocol/server-github"]
      allowTools: ["get_*", "list_*", "search_*"]
      trustReadOnly: false
  ```
  - 启动不因离线 MCP 卡住守护进程，每个服务独立后台退避重连，支持 `/mcp` 查看状态与手动重连。

## 斜杠控制指令

所有控制指令均走快路径即时响应，且**仅接受已绑定人类主人本人发出**（同伴机器人与非主人消息一律忽略；Telegram 群支持 `/cmd@机器人用户名` 定向发送）：

| 指令 | 说明 |
| --- | --- |
| `/y [短码]` | 显式批准当前挂起的高危工具操作（同 `/approve`） |
| `/n [短码]` | 显式拒绝当前挂起的高危工具操作（超时 5 分钟自动拒绝；同 `/deny`） |
| `/bindgroup [别名\|绑定码]` | Telegram 群内一步绑定当前群；QQ 私聊生成 10 分钟绑定码，群内 `@机器人 /bindgroup <码>` 完成绑定 |
| `/reload` | 原子热重载 `config.yaml`、人设 `AGENT.md`、`skills/`、主动策略与 MCP（不断开在线 Telegram/QQ 连接） |
| `/mcp [reconnect <名称>]` | 查看所有 MCP 服务器连接状态、工具数量或立即触发重连 |
| `/skills` | 查看当前 Agent 可用技能目录及因依赖缺失隐藏的技能状态 |
| `/memory` | 查看当前房间作用域记忆概况与档案体积预算占用 |
| `/schedules [delete <名称>]` | 查看或取消持久化定时提醒与周期任务 |
| `/compact [关注点]` | 手动触发预压缩记忆提炼与当前房间上下文摘要压缩 |
| `/model [provider/model [推理档位]]` | 查看或切换当前房间的活跃模型与推理深度 |
| `/mode [ask\|auto\|bypass]` | 查看或切换当前房间的交互审批策略 |
| `/cd [路径]` | 查看或切换当前房间的默认工作目录 |
| `/new` | 执行记忆提炼并开启新的对话段文件（长期记忆保持不变） |
| `/stop` | 立即中止当前任务、清空私聊防抖缓冲与挂起审批 |
| `/status` | 查看在线渠道、房间状态、活跃模型、目录与全量用量统计 |
| `/help` | 显示全部可用斜杠控制指令 |
