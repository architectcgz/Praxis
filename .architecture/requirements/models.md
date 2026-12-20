---
id: req-models
layer: requirement
access: read-only
covers: [REQ-MODEL-01, REQ-MODEL-02]
depends: [req-overview]
read_when: 梳理、实现或验收本地配置管理、密钥分离、热重载与官方/中转/国产大模型兼容能力时读取。
---

# 模型接入与配置管理需求

### REQ-MODEL-01：可读单主配置、密钥分离与热重载
- **背景**：个人长期运维单个或多个独立 Praxis 实例时，每个实例需要一份人类友好、可版本化对照的统一配置文件，同时把所有 API Key 与机器人凭据安全隔离在受保护的独立密钥文件中，并在调整人设、模型或技能时无需重启断开在线渠道连接。
- **用户能力**：
  - 每个数据目录采用单一人类可读主配置（`config.yaml`）统一管理模型目录、Telegram 单机器人渠道、QQ 单机器人渠道、主动关怀策略、工具安全与 MCP 服务器；所有敏感凭据（模型 API Key、`TELEGRAM_BOT_TOKEN`、`QQ_CLIENT_SECRET` 等）通过环境变量占位符从操作系统环境或私有权限密钥文件（`secrets.env`）解析，杜绝明文混散。
  - 全新环境首次启动或执行初始化子命令（`praxis init --data-dir ...`）时，自动生成带清晰注释的默认配置模板、密钥模板与默认主 Agent 人设（`agents/primary/AGENT.md`），并提供健康诊断子命令（`praxis doctor`）快速核验配置、密钥、渠道与环境状态。
  - 启动与配置加载明确区分文件缺失、语法/字段非法（精确指出路径与字段）与尚未配置可用模型三种状态；支持通过 `/reload` 在线原子热更新模型目录、人设、技能、审批与主动策略配置，不影响在线 Telegram 长轮询与 QQ 网关连接。
- **边界**：不提供图形或网页配置后台；严禁在任何回复、日志或状态查询中回显密钥原文。
- **验收**：
  1. 全新目录执行 `praxis init` 或首次启动后自动生成可用模板；补填模型与渠道密钥后无需额外手工建表即可正常运行。
  2. 配置文件存在语法错误或缺失引用的密钥变量时，错误明确指出具体文件与键名而不泄露密钥内容。
  3. 修改模型目录或人设后发送 `/reload`，下轮对话立即生效且 Telegram 与 QQ 渠道保持在线不断连。
- **关联设计**：`contract-error-protocol`, `contract-validation`, `design-config`, `design-bootstrap`, `design-daemon`

### REQ-MODEL-02：官方与第三方中转/国产模型兼容及运行时选用
- **背景**：个人用户常混合使用官方接口（OpenAI、Anthropic）与第三方聚合中转站或国产大模型（DeepSeek、Qwen、GLM、Kimi 等），不同进程实例与不同任务适合搭配不同成本与推理深度的模型。
- **用户能力**：
  - 兼容主流官方模型接口、带自定义路径前缀的第三方中转站及国产大模型（支持按模型能力开关控制令牌上限字段、Prompt Cache、流式用量上报、严格 Schema 以及推理思考内容 `reasoning_content` 解码与同回合续传）。
  - 支持全局网络代理策略（跟随环境、直连或显式代理）并由模型请求、Telegram Bot API 长轮询、QQ API、MCP 与网页抓取统一共享复用。
  - 支持在人设中指定默认模型，并支持主人通过 `/model [provider/model [推理档位]]` 在运行时切换当前房间的活跃模型与推理深度；切换仅影响后续新回合，不干扰正在运行的任务。
  - 文本长度估算准确适配中英文混合场景，避免中文对话被高估而过早触发压缩。
- **边界**：运行时 `/model` 临时切换不反向覆盖磁盘 `config.yaml`；未配置可用模型时明确提示而不虚构默认项。
- **验收**：
  1. 配置官方接口、带自定义路径前缀（如 `/v4`、`/compatible-mode/v1`）的中转或国产思考模型后，流式文本、思考过程与工具调用均可正常完成。
  2. 配置显式代理后，模型接口、Telegram `getUpdates` 长轮询与 `web_fetch` 均可复用同一代理策略正常通信。
  3. 运行中途执行 `/model` 切换，当前在途回合仍沿用启动时的模型快照，下一回合生效新模型。
- **关联设计**：`design-core`, `design-config`, `design-provider`, `design-modelcall`, `design-daemon`
