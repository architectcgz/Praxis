---
id: contract-error-protocol
layer: contract
access: read-only
covers: [REQ-EXEC-01, REQ-EXEC-02, REQ-MODEL-01, REQ-TOOL-01, REQ-HIST-02, REQ-UI-03]
read_when: 任意定义、包装、传播、落盘或前端渲染错误码与失败参数的模块开发时必读。
---

# 错误码与失败协议契约（`error-protocol`）

## 1. 适用边界与不变量

- **全出口统一契约**：SDK 方法返回、Wails 桌面绑定、实时事件、JSONL 持久化记录、工具回执与启动失败提示全部共享唯一结构化失败形状 `{ code, params? }`（`core.Failure`），**后端严禁构造或透传自由文本 `PublicMessage`**。
- **展示与诊断彻底分离**：
  - 后端领域层只产出稳定错误码、受控白名单 `params` 与内部诊断错误链（`Cause`），严禁通过字符串裁剪或正则从 `err.Error()` 提取语义；
  - 原始错误链（含栈上下文、OS/SQL/上游 HTTP 细节）仅在消费边界写入 `praxis.log` 一次（Handle Errors Once）；
  - 桌面 React 与未来 Flutter 客户端各自依据 `{ code, params? }` 查本地化映射表渲染面向用户的提示文案，程序分支严格依赖 `code`。
- **白名单脱敏红线**：`params` 只能包含对应错误码显式声明的安全受控键（如 `path`、`field`、`reason`、`offset`、`httpStatus`、`retryCount`、`limit`），严禁写入 API Key、配置原文、原始用户输入值、未注册配置键、上游 HTTP/SSE 响应正文或 `err.Error()`。
- **主错优先与双错保留**：
  - 仅补充调用上下文时用 `fmt.Errorf("...: %w", err)` 保留原码；进入新语义边界才重分类，并去掉见同码即短路的包装捷径。
  - 主操作失败与回滚/关闭/取消次错并存时，由操作所有者显式指定唯一主错误经 `%w` 保留错误链契约，次错仅通过 `%v` 附入诊断文本或当场记日志留痕（不塞入 `Unwrap` 链污染上游 `errors.Is` 分支）；仅平级且无控制流分支冲突的多错聚合（如多观察者 Hook、批量关闭）使用 `errors.Join`。严禁次错覆盖主错或按并发完成顺序抢码。

---

## 2. 核心数据结构与稳定错误码表

### 2.1 公共数据结构

```go
// 对外、事件、JSONL 与工具回执统一使用的结构化失败值（backend/core）
type Failure struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// 后端内部错误载体（支持 errors.Is / errors.AsType）
type Error struct {
	Code   ErrorCode
	Params map[string]any
	Cause  error
}
```

**Wails 桌面绑定原生错误通道**（全部绑定方法直接返回标准 Go `(T, error)` 或 `error`，由 Wails 3 原生 `ServiceOptions.MarshalError` 编码结构化失败载荷）：

```go
// 每个 Wails 绑定服务注册时均显式传入同一 MarshalError 函数：
application.NewServiceWithOptions(svc, application.ServiceOptions{
	MarshalError: marshalBindingError,
})
```

- 业务失败时，Go 绑定方法返回脱敏后的安全 `error`（其 `Error()` 仅输出稳定错误码，绝不暴露内部 `Cause.Error()`），并由 `ServiceOptions.MarshalError` 将 `{ code, params? }`（`core.Failure`）序列化写入前端 `RuntimeError.cause`；
- 前端 `@wailsio/runtime` 收到业务失败时以 `RuntimeError` reject（结构化载荷位于 `err.cause`）；桥接不可用、传输故障或框架级 `ReferenceError`/`TypeError` 由 `frontend/src/api/bindings.ts` 唯一入口统一归一为 `AppError`（`binding_unavailable` / `generic.internal_error`），同时保留 Wails 3 原生 `CancellablePromise<T>` 取消链路。

### 2.2 稳定错误码全表（4 组）

#### 组 A：宿主 / RPC 传输与通用业务码

| 错误码 | 语义 | 允许的 `params` 白名单 |
| --- | --- | --- |
| `invalid_request` | 宿主/绑定入参格式或必填校验失败 | `field?`, `reason?` |
| `binding_unavailable` | 前端桥接不可用或传输层崩溃兜底 | 无 |
| `request_canceled` | 调用方主动取消请求或显式停止执行 | 无 |
| `request_timeout` | 请求、提交阶段任务或应用退出预算超时 | 无 |
| `application.startup_failed` | 应用启动初始化失败 | `reason?`（如 `"timeout"`, `"instance_locked"`） |
| `generic.invalid_value` | 领域边界值非法（含分页游标越界/非行边界） | `field?`, `reason?` |
| `generic.not_found` | 项目、会话、Agent 或目标资源不存在 | `resource?`（`"project"\|"session"\|"agent"\|"approval"`） |
| `generic.internal_error` | 未知内部错误，含普通 Hook 故障及外层仍有效时的 Hook 局部超时 | 无 |
| `input.rejected` | 仅输入检查通过专用 `InputRejection` 主动拒绝 | `message?`：专供用户阅读的安全纯文本 |
| `request.conflict` | 重复打开、会话未打开、操作互斥、项目仍有注册会话、重复创建、标题过期或审批冲突 | `resource?`, `reason?`（如 `opening`、`already_open`、`not_open`、`closing`、`deleting`、`sessions_open`、`title_conflict`） |
| `execution.storage_error` | 磁盘、SQLite 或日志读写/刷盘 I/O 失败 | 无 |
| `execution.provider_error` | 模型服务商网络、鉴权、限流或上游协议失败 | `httpStatus?`, `reason?` |
| `execution.contract_error` | 本地请求构造、响应契约违背或不可重试序列化失败 | 无 |

#### 组 B：领域与数据状态码

| 错误码 | 语义 | 允许的 `params` 白名单 |
| --- | --- | --- |
| `configuration.read_failed` | 配置文件缺失、无权限或读取失败 | `path` |
| `configuration.invalid` | 配置文件语法错、字段非法、缺必需角色或所选 Provider 缺凭据 | `path?`, `field?`, `reason?`, `offset?`, `providerId?` |
| `project.invalid` | 项目路径非法、非目录或请求要求启用而项目已归档 | `field?`, `reason?` |
| `agent.executing` | 目标会话的主任务从提交到收尾期间或空闲主动压缩已占槽 | 无 |
| `model.not_configured` | 未配置可用模型或所选模型/推理档位不存在（`ModelCatalog.Get` 未命中返回无参错误，不回显未验证入参） | 无 |
| `storage.incompatible_version` | 数据库或历史文件版本不受支持（保留原文件不动） | `path?`, `version?` |
| `storage.corrupted` | 历史含损坏完整行、元数据损坏、库损坏或缺表（保留原文件不动） | `path?` |

#### 组 C：Run 终态与模型请求失败码（写入 `run_summary.error` / `error.error` / `run_ended`）

| 错误码 | 语义 | 允许的 `params` 白名单 |
| --- | --- | --- |
| `execution_timeout` | 模型请求、摘要或审核超时 | `stage?`（`"iteration"\|"summary"\|"risk_review"`） |
| `execution_provider_error` | 模型服务商调用失败（重试耗尽或不可重试） | `httpStatus?`, `reason?` |
| `execution_resource_limit` | 必留上下文或固定开销超出模型窗口上限 | `limit?` |
| `execution_storage_error` | 执行期间历史追加或终态刷盘失败 | 无 |
| `execution_contract_error` | 请求编码、预算契约或上游响应格式违背 | 无 |
| `execution_interrupted` | 崩溃恢复收敛或无可靠终态的中断 | 无 |
| `request_canceled` | 用户显式停止 Run | 无 |
| `execution_cancelled` | 会话关闭、主 Run 级联停子或外部取消 | 无 |
| `execution_failed` | 其他未细分执行失败兜底 | 无 |

> 模型请求失败直接复用组 C 错误码，并通过 `ModelRequestError.Stage`（`iteration` / `summary` / `risk_review`）区分触发阶段，不单独新造 `model.*_failed` 码。

#### 组 D：工具回执失败码（写入 `tool_result.error`）

| 错误码 | 语义 | 允许的 `params` 白名单 |
| --- | --- | --- |
| `invalid_tool_call` | 模型传入的工具参数缺失、非法或路径/目标类型无效 | `field?`, `reason?` |
| `tool_not_available` | 工具未注册、已禁用、延迟工具未加载或超出子代理最小权限 | `reason?` |
| `tool_execution_failed` | 工具执行期失败（含原生工具执行错误与补丁应用失败） | `reason?` |
| `tool_timeout` | 工具单次执行超过超时上限（如 `bash`、`search_files`；`bash` 保留已捕获的部分输出或转存路径避免重复执行副作用） | 无 |
| `tool_interrupted` | 工具被外部取消、崩溃恢复闭合或结果未确认 | `reason`（`"canceled"\|"interrupted"\|"unconfirmed"`） |
| `tool_output_save_failed` | 超长输出写入临时转存文件失败 | 无 |
| `tool_risk_denied` | `auto` 模式模型风险审核判定危险并拒绝 | 无 |
| `tool_approval_denied` | 用户在人工审批中拒绝执行 | 无 |

### 2.3 明确不进入错误码表的非错误状态

- `subagent_wait` 超时（正常业务状态 `status: "timed_out"`，子代理继续运行）；
- `bash` 命令的非零 `exitCode`（工具本身正常执行完毕并交付输出与退出码）；
- 模型正常 `stopReason`（如 `completed`、`tool_calls`、`max_tokens`）；
- AI 风险审核升级人工审批时展示的纯文本风险提示（仅作人工审批界面的信息提示，不混入 `tool_risk_denied` 错误载荷，也不参与程序分支）。

---

## 3. 传播与消费规则

- **生产与映射边界**：
  - `storage`、`config`、`provider`、`tools`、`session`、`run` 直接构造 `core.Error` 或 `core.Failure`；`internal/**` 不反向依赖 `wails`；
  - `provider/httpclient` 与各协议解码器在 HTTP/SSE 边界即刻将上游报错收敛为 `execution.provider_error` / `execution_provider_error` + 受控 `httpStatus`/`reason`，阻断上游响应正文流出；
  - `sdk` 直接返回 `*core.Error`；`wails/bindings` 将其编码为脱敏安全错误并经 `ServiceOptions.MarshalError` 序列化 `*core.Failure` 至 `RuntimeError.cause`；
  - RPC 点分码与 Run 下划线终态码之间仅通过显式映射表互转，禁止字符串替换。
- **提交边界**：接纳前错误直接由 RPC 返回；接纳后未能提交用户消息，由 `run_not_started.error` 携带同一失败结构。检查任务 Context：外层取消或超时优先；会话已关门拒绝进入写入时为 `request.conflict`。仅 `BeforeUserInput` 的显式拒绝映射 `input.rejected`。用户消息同步写入失败为 `execution.storage_error`。提交后的失败按 Run 结算，普通 Hook 故障从 `generic.internal_error` 映射为 `execution_failed`。
- **主动压缩边界（`CompactSession`）**：调用方占槽前或等待期间上下文取消/超时归类为 `request_canceled` / `request_timeout`；内部摘要模型请求超时归类为 `execution_timeout`（`stage: "summary"`）；会话关闭或应用退出触发的中止归类为 `execution_cancelled`；历史读盘或摘要同步刷盘失败归类为 `execution_storage_error`；`ModelCatalog.Get` 未命中返回无参 `model.not_configured`（不回显未验证入参）。
- **专用提示白名单**：只从类型化拒绝值的专用字段取 `params.message`，不得从错误字符串解析。仅允许有效、非空、长度受限的 UTF-8 纯文本，不含敏感值、原始输入、日志或诊断。无效时省略该键，界面回退到本地化默认拒绝文案。禁止 HTML/Markdown 渲染、按文本分支或将本例外扩展至其他错误码。
- **取消等待**：关闭会话、删除会话或项目一旦接纳，`request_canceled` 只说明调用方不再等待，不代表操作撤销。应用退出预算耗尽返回 `request_timeout` 并记录未完成阶段。
- **未确认落盘**：终态写入失败发 `run_exited_uncommitted`（`execution_storage_error`），仍须释放槽位，不伪造 `run_ended`。
- **前端消费红线**：
  - `frontend/src/api/bindings.ts` 是唯一入站错误归一出口，从 Wails 3 `RuntimeError.cause` 提取 `{ code, params? }` 并将其他 reject 统一归约为 `AppError { code, params?, message }`，同时保留 `CancellablePromise<T>` 取消能力；
  - 前端为组 A+B、组 C、组 D 建立**编译期穷尽 `Record<Code, ...>` 渲染表**，所有程序逻辑严格按 `code` 分支，禁止对工具输出或错误信息做正则猜测。

---

## 4. 最小合法样例

**Wails 绑定配置校验失败 `RuntimeError.cause` 载荷**：

```json
{
  "code": "configuration.invalid",
  "params": {
    "path": ".praxis/config/models.json",
    "field": "defaultModel",
    "reason": "unknown_model"
  }
}
```

**历史 JSONL 工具超时回执错误与模型限流错误**：

```json
{"code":"tool_timeout"}
{"code":"execution_provider_error","params":{"httpStatus":429}}
```

**无需动态参数的忙态冲突 `RuntimeError.cause` 载荷**：

```json
{
  "code": "agent.executing"
}
```
