---
id: contract-validation
layer: contract
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-EXEC-01, REQ-MODEL-01, REQ-TOOL-01, REQ-TOOL-02, REQ-HIST-02]
depends: [contract-error-protocol]
read_when: 任意新增接口入参、配置文件、磁盘反序列化、外部模型响应、工具参数或安全路径校验前必读，防止校验乱层与重复校验。
---

# 校验分层与职责边界契约（`validation`）

本契约将 [code-style.md](../../../code-style.md) 的“边界一次校验，内部直接消费可信数据”落细为全仓唯一校验归属表，明确**谁负责校验什么、谁严禁重复校验**。

---

## 1. 适用边界与核心不变量

1. **六处不可信边界，各自一次完成**：系统内仅存在 6 处不可信数据入口（`B1..B6`）；输入格式校验与文本规范化只在对应边界执行**一次**，进入内部调用链后按可信数据原样消费，禁止层层 `Trim`、层层判空或重复正则检查。
2. **禁止校验内部常量与内部构造产物**：完全由后端代码字面量或内部流程组装的结构体、Schema 与事件对象，严禁在运行热路径中重复格式解析或 `Validate()`。
3. **解析产物直接复用**：同一份载荷（如工具 JSON 参数、补丁正文、配置文件）在准备或加载边界完成结构化解析后，直接传递强类型产物至执行阶段，禁止丢弃并重新解析原文。
4. **格式校验与动态业务状态校验正交分离**：静态格式校验只驻留不可信边界；运行期动态约束（如项目是否 `active`、会话是否忙、标题是否并发冲突、上下文是否超窗）由掌握对应状态的模块负责。
5. **错误统一走 `contract-error-protocol`**：任意边界校验失败均产出稳定 `core.Error`（`{ code, params? }`），严禁把原始用户输入值、密钥或解析器原始文本塞入 `params`。

---

## 2. 六大不可信边界校验归属矩阵

| 编号 | 不可信边界 | 唯一归属模块 | 负责校验与规范化的内容 | 错误码归属 |
| --- | --- | --- | --- | --- |
| **B1** | **外部宿主入参边界** | `backend/sdk/` 公开方法入口（Wails 与未来 Flutter 共用唯一入口） | 1. 必填非空、长度与有效 UTF-8；<br>2. 用户输入文本（项目名、会话标题、搜索词、任务正文）按规则仅在入口处理，任务正文校验非空与 UTF-8，保留原文换行和缩进；<br>3. 具体会话请求同时检查项目和会话 ID；资源 ID 合法性（`validResourceID` 防路径字符与保留名）、审批模式枚举、目录续页时间和 ID 的完整性、分页 `limit > 0` 与 `before >= 0` 基础范围、本地项目路径规范化绝对路径格式。 | `invalid_request` / `project.invalid` |
| **B2** | **本地配置文件边界** | `backend/internal/config/` | 1. JSON/YAML 基础语法与无尾随脏数据；<br>2. **只校验系统实际消费的字段**（忽略未知多余字段）；<br>3. 展示文本首尾 `TrimSpace` 一次（API Key 原样保留）；<br>4. 交叉语义校验（协议枚举、正数窗口与输出上限、`defaultModel`、可选标题模型与推理档位存在性、`tools.json` 工具已注册且非系统内置、必需 `primary`/`delegate` 目录存在且非符号链接）。 | `configuration.read_failed` / `configuration.invalid` |
| **B3** | **磁盘持久化反序列化边界** | `backend/internal/storage/`（`sqlite` / `history`） | 1. 数据库版本、必需表列及行值；普通文件检查（拒符号链接），正常尾部常数时间检查，异常半行按契约备份截断；<br>2. 磁盘 JSON 严格解码（`DisallowUnknownFields`、无尾随字节）、`HistoryHeader.Version == 1`、记录 `kind` 与必填载荷一致；<br>3. 显式分页游标 `before` 的文件物理边界核验（`headerEnd <= before <= fileSize` 且前一字节为 `\n`）。 | `storage.incompatible_version` / `storage.corrupted` / `generic.invalid_value` / `execution.storage_error` |
| **B4** | **外部模型 HTTP/SSE 响应边界** | `backend/internal/provider/` | 1. 协议前提（所选 Provider 凭据非空、协议受支持、请求编码合法）；<br>2. HTTP `2xx` 与内容类型（非流式 `Complete` 校验 `application/json` 与限长读取，流式 `Stream` 校验 `text/event-stream`）；<br>3. 非流式完整 JSON 响应与 SSE 流帧（单帧上限 2 MiB）格式合法性、协议块与工具调用结构解码、`reasoning_state` 结构校验、未声明工具却返回工具调用的协议违背；<br>4. 上游错误限长脱敏并标注可重试性。 | `configuration.invalid` / `execution_provider_error` / `execution_contract_error` |
| **B5** | **模型生成业务输出边界** | 工具参数：`run/toolexecution` + `tools`；风险审核：`run/approval/review`；智能标题：`core/naming` | 模型输出属于不可信外部输入：<br>1. `toolexecution` 校验工具已注册、未禁用、在当前 Agent 授权与已加载集合内（延迟加载不扩权、子代理严守最小只读权限）；<br>2. 各内置工具（`read_file`/`search_files`/`apply_patch`/`bash`/`subagent`）解析并校验模型 JSON 参数，解析后的强类型结构直接执行；<br>3. `approval/review` 校验风险审核 `StopReason` 与 JSON 判定结构（`safe`/`dangerous`/`uncertain` 及理由字节上限）；<br>4. Naming 只接受有效非空的标题文本，非法结果只记录诊断并保留普通标题。 | `invalid_tool_call` / `tool_not_available` / `execution_contract_error` |
| **B6** | **真实 OS 副作用边界** | `backend/internal/platform/path.go` + `backend/internal/tools/` + `backend/sdk/` | 紧贴真实文件读写、搜索、命令启动或文件定位前必检：工具侧按当前项目根目录解析相对路径（允许绝对与跨目录路径）并实检目标存在性与文件/目录类型；数据根目录、主日志与会话私有临时输出目录隔离仍由 `platform.ResolveInRoot` 实检防逃逸。 | `invalid_tool_call` / `project.invalid` |

---

## 3. 动态业务前置条件归属（非静态格式校验）

以下检查依赖运行期可变状态，由对应状态所有者在锁内或准入点执行，不与 `B1..B6` 混淆：

| 模块 | 动态业务校验职责 | 典型错误码 |
| --- | --- | --- |
| `backend/sdk` | 在 B1 后核验项目真实路径、目录归属和可编辑字段；按项目取得操作资格，归档、删除排除任何注册会话。创建读持久化状态，提交与审批读取共享启用状态 | `request.conflict` / `project.invalid` / `generic.not_found` |
| `internal/core/project`、`internal/core/session` | 项目内注册唯一性、归档只读、会话 opening/open/closing/deleting、在途操作与写入准入 | `request.conflict` / `project.invalid` |
| `internal/core/run` | 单会话提交至结算的互斥、模型及档位是否可用、子代理配额，输入只读检查和取消分类 | `agent.executing` / `model.not_configured` / `input.rejected` / `generic.internal_error` / `request_canceled` / `request_timeout` |
| `core/run/approval` | 审批单是否仍处于待裁决态、是否匹配当前 `runId`/`callId`（防重复裁决与取消后过期裁决） | `generic.not_found` / `request.conflict` |
| `context` 与 `internal/core/run`（Loop） | 活跃上下文 + 固定开销是否触发压缩或必留原文已超模型窗口上限 | `execution_resource_limit` |
| `internal/storage/sqlite` | 项目目录唯一键、标题条件更新及关联约束；不从用户提供的两个 ID 推断归属 | `request.conflict` / `generic.not_found` |

---

## 4. 严禁重复校验的内部可信区（防乱层红线）

- **`backend/wails/`**：不单独维护平行入参校验包——仅做桌面 RPC 绑定转发、系统原生文件对话框与 `ServiceOptions.MarshalError` 错误编码，全部外部入参校验统一收口在 `backend/sdk/`（确保 Wails 与未来 Flutter 共享唯一校验实现）。
- **`backend/internal/modelcall/`**：**零业务内容校验**（无 `Validate`、无预算评估、不重验模型配置），只负责纯净单次模型请求（非流式 `Complete` / 流式 `Stream`）与通用重试包装。
- **`backend/internal/core/project/`、`backend/internal/core/session/` 与 `backend/internal/core/run/`**：信任上游已过 `B1/B2/B3` 的 ID、规范化字符串与配置快照，不再重复判空、裁剪或校验内部构造的 `HistoryEntry` / `Event`；运行期动态条件仍在准入点或执行时检查。输入 Hook 不返回替换文本；标题裁剪只作用于独立展示值。
- **`backend/internal/storage/`**：只负责磁盘格式完整性、SQLite 唯一/条件约束与游标物理边界，不承担 `project.State == active` 或权限类业务规则判断。
- **`frontend/`**：仅做 UI 体验防呆（如空输入禁点发送、提交忙碌态防连点），不承担安全校验边界，也不靠解析错误文案推断校验失败类型。
