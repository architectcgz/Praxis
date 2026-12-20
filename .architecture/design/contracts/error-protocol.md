---
id: contract-error-protocol
layer: contract
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-MODEL-01, REQ-TOOL-01, REQ-TOOL-03, REQ-HIST-02]
depends: []
read_when: 任意定义、包装、传播、落盘或面向聊天渠道输出错误与脱敏提示的模块开发时必读。
---

# 错误协议与脱敏契约（`error-protocol`）

## 1. 适用边界与不变量

- **生产方**：`config`、`storage`、`memory`、`skill`、`toolcore`、`tools`、`mcp`、`provider`、`modelcall`、`context`、`approval`、`toolexec`、`engine`、`proactive`、`channel`、`daemon`、`bootstrap`。
- **消费方**：`modelcall.Retry`（依据 `Retryable` 与 `Kind` 决定重试）、`storage/transcript`（落盘脱敏错误摘要）、`daemon` / `channel`（向用户输出 `UserMessage`）、`platform.Logger`（在唯一消费边界记录脱敏诊断链 `Cause`）。
- **核心不变量**：
  1. **展示与诊断彻底分离**：`AppError` 明确分离**面向用户的安全文案 `UserMessage`**与**仅供内部诊断的错误链 `Cause`**。聊天渠道与轨迹落盘只允许消费 `Kind`、`Reason`、`HTTPStatus` 与 `UserMessage`，严禁将原始 `Cause.Error()`、堆栈、系统路径隐私、API Key、`clientSecret` 或上游 HTTP 响应正文直接发送给用户或写入轨迹。
  2. **统一 8 大错误类别**：全系统所有业务与基础设施失败均收敛至唯一 8 种 `ErrorKind`，程序分支严格依据 `Kind`（辅以少量受控 `Reason` 与 `Retryable` 标志），严禁对错误文案做正则或子串猜测。
  3. **单点日志记录（Handle Errors Once）**：`Cause` 错误链仅在最外层消费边界（如 `daemon` 入口、任务结算、MCP 监督器或 CLI 退出边界）向 `praxis.log` 记录一次，且经过 `platform.Logger` 自动敏感键脱敏。
  4. **主错优先与双错保留**：仅补充上下文时使用 `fmt.Errorf("...: %w", err)` 保留底层 `*core.AppError`；进入新语义边界时通过构造函数重新归类并将原错挂入 `Cause`。主操作失败与清理/回滚次错并存时，保留主错作为 `%w` 契约，次错仅通过 `%v` 附入诊断或当场记日志，严禁次错覆盖主错。

---

## 2. 数据结构与 8 大错误类别

### 2.1 `core.AppError` 结构定义（`backend/core`）

```go
type ErrorKind string

const (
	ErrInvalid    ErrorKind = "invalid"    // 入参、工具参数、路径或格式非法
	ErrConfig     ErrorKind = "config"     // 配置文件读取、语法/语义校验、密钥缺失或模型未配置
	ErrPermission ErrorKind = "permission" // 非主人未授权、PathGuard/SSRF 拦截、工具未授权或审批拒绝
	ErrNotFound   ErrorKind = "not_found"  // 房间、代理、技能、模型、定时任务或待审批单不存在
	ErrConflict   ErrorKind = "conflict"   // 唯一键冲突、单实例锁占用、房间关闭中或审批重复/已过期
	ErrStorage    ErrorKind = "storage"    // SQLite/JSONL/记忆/溢盘读写故障、数据损坏或主版本不兼容
	ErrUpstream   ErrorKind = "upstream"   // LLM 官方/中转、MCP 服务器、Telegram/QQ 平台或网页抓取外部故障
	ErrExecution  ErrorKind = "execution"  // 执行中止、超时、上下文资源超限或未预期内部故障
)

type AppError struct {
	Kind        ErrorKind // 必填：8 种稳定错误类别之一
	Reason      string    // 可选受控细分标识，如 timeout / canceled / resource_limit / interrupted / corrupted / incompatible_version / risk_denied / approval_denied / ssrf_blocked / path_denied
	UserMessage string    // 必填：面向用户的安全可读简明提示（严禁含密钥、原文或未脱敏 err.Error()）
	Retryable   bool      // 仅瞬态上游或网络故障可置 true，供 modelcall.Retry 判断
	HTTPStatus  int       // 可选：上游 HTTP 状态码（仅 ErrUpstream）
	Cause       error     // 可选：内部原始错误链，支持 Unwrap()，绝不直接向用户输出
}
```

### 2.2 8 类错误边界对照表

| `Kind` | 典型场景 | 常用受控 `Reason` | `Retryable` 语义 |
| --- | --- | --- | --- |
| `invalid` | 斜杠参数非法、工具 JSON 非对象或字段缺失、Cron 表达式非法、路径格式非法 | `invalid_args`, `invalid_path`, `invalid_schedule` | 恒为 `false` |
| `config` | `config.yaml`/`AGENT.md`/`SKILL.md` 语法或字段错、`${VAR}` 密钥缺失、未配置可用模型 | `missing_file`, `invalid_schema`, `missing_secret`, `model_not_configured` | 恒为 `false` |
| `permission` | 非主人发消息、`PathGuard` 拦 `~/.praxis/` 或密钥路径、SSRF 拦内网 IP、工具/技能未绑定、审批或风险审核拒绝 | `unauthorized`, `path_denied`, `ssrf_blocked`, `tool_not_allowed`, `approval_denied`, `risk_denied` | 恒为 `false` |
| `not_found` | 房间别名、Agent、技能名、定时任务名、审批短码或目标文件不存在 | `room`, `agent`, `skill`, `schedule`, `approval`, `file` | 恒为 `false` |
| `conflict` | 单实例锁已被占用、活跃定时任务同名、审批已被裁决或过期、房间正在关闭 | `instance_locked`, `duplicate_name`, `approval_resolved`, `room_closing` | 恒为 `false` |
| `storage` | SQLite 读写失败、JSONL 追加/刷盘失败、完整行损坏、不支持的主版本、溢盘失败 | `io_failed`, `corrupted`, `incompatible_version`, `spill_failed` | 恒为 `false` |
| `upstream` | 模型接口 4xx/5xx/断流/空块契约违背、MCP 连接或调用失败、Telegram/QQ API 异常、网页抓取失败 | `http_error`, `stream_broken`, `contract_violation`, `mcp_error`, `channel_error` | 仅 408/429/5xx、网络断流、意外 EOF 与流读超时可为 `true`；确定性 `*url.Error`/TLS `x509`/400/401/403 恒为 `false` |
| `execution` | 用户 `/stop`、模型/工具/审批 5 分钟超时、必留上下文超出模型窗口、崩溃恢复中断、内部兜底异常 | `canceled`, `timeout`, `approval_timeout`, `resource_limit`, `interrupted`, `internal` | 恒为 `false` |

### 2.3 明确不归类为错误的正常状态

- `shell` 命令正常结束但返回非零退出码（属于工具正常输出，交付输出与 `exitCode`）；
- 主动关怀返回 `[NO_REPLY]` 或群聊成员返回 `[PASS]`（正常静默控制信号）；
- 模型正常停止原因（`completed`、`tool_calls`、`max_tokens`、`stop_sequence`）；
- `auto` 风险审核判定不确定并附带纯文本说明升级人工确认（`RiskNote` 仅作展示信息，不构成错误）。

---

## 3. 传播、落盘与脱敏边界

- **上游错误即时收口**：`provider`、`mcp`、`channel/telegram`、`channel/qq` 与 `tools/web` 必须在收到外部错误的第一时间构造 `AppError`，将上游原始响应正文截断并仅保留于 `Cause`（日志记录时脱敏），`UserMessage` 仅提供类似“模型服务限流（HTTP 429），稍后可重试”或“MCP 服务暂时不可用”的安全摘要。
- **确定性网络错误禁重试**：解析失败的 URL、非法协议、DNS 明确错误或 TLS `x509` 证书错误一律标记 `Retryable: false`，避免无效等待消耗用户时间。
- **JSONL 轨迹错误序列化（`ErrorSummary`）**：落盘至 `msg.blocks[].err` 或 `run_end.err` 时，仅序列化 `{ kind, reason?, message, httpStatus? }`（使用 `UserMessage`），严禁写入 `Cause`。
- **兜底保护**：消费边界遇到未经 `AppError` 包装的普通 Go `error` 时，在渠道输出统一降级为通用安全提示（如“执行遇到内部错误，请查看本地诊断日志”），绝不直接回显 `err.Error()`。

---

## 4. 最小合法样例

**工具拒绝敏感路径（`msg` 中 `tool_result` 的 `err` 字段）**：

```json
{"kind":"permission","reason":"path_denied","message":"拒绝访问受保护的配置或密钥路径。"}
```

**上游中转站限流（`run_end.err` 或 `trace` 记录）**：

```json
{"kind":"upstream","reason":"http_error","httpStatus":429,"message":"模型接口触发限流（HTTP 429），重试后仍未成功。"}
```

**审批 5 分钟超时自动拒绝（`tool_result.err`）**：

```json
{"kind":"execution","reason":"approval_timeout","message":"等待主人确认超时（5 分钟），已自动拒绝执行。"}
```
