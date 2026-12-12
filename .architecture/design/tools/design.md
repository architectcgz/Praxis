---
id: design-tools
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol, contract-validation, design-core]
read_when: 开发或修改工具接口、注册表、授权工具集 ToolSet 与延迟加载（list_tools/load_tools）、内置目录工具、主子协作工具或超长输出转存时读取。
---

# 工具体系与延迟加载（`tools`）设计

## 1. 职责与非职责

- **负责**：
  - 定义 Provider 中立的工具接口 `Tool`、`ToolDefinition`、`PreparedCall` 与结构化 `ToolResult`，严格拆分“参数解码与冻结准备（B5）”与“真实执行（B6）”两阶段。
  - 维护启动期冻结的全局 `ToolRegistry`（区分 `BusinessTool` 可配置业务工具与 `SystemTool` 不可配置系统内置工具），向 `config` 提供只读注册视图。
  - 实现授权工具集 `ToolSet` 与按需延迟加载元工具（`list_tools` / `load_tools`），在当前 Agent 授权且未禁用的子集内提供初始/延迟目录视图、已加载工具过滤、按名解析、原子加载与最小权限委派校验。
  - 实现核心内置工具（`read_file`、`search_files`、`apply_patch`、`bash`）、动词开头的主子协作工具（`list_subagents`、`start_subagent`、`wait_subagent`、`list_subagent_definitions`、`cancel_subagent`、`report_to_main`）以及超长输出流式截断转存（`spill.go`）。
- **不负责**：
  - 不承担审批策略裁决、人工挂起或 `auto` 风险审核（归属 `run/approval`，仅由主代理绑定）。
  - 不负责单轮工具批次并发调度或 Hook 触发（归属 `run/toolexecution`），也不负责业务事件推送（归属 `run`）。
  - 不提供操作系统级进程沙箱或外部动态插件市场；不读写会话 JSONL 历史。

## 2. 对外接口

### 构造与装配依赖

- `NewRegistry() *ToolRegistry`：启动期注册全部业务工具与系统保留名，装配完成后只读共享。
- 内置工具工厂：`NewReadFile(limits)`、`NewSearchFiles(rgPath, limits)`、`NewApplyPatch(limits)`、`NewBash(shell, limits)`、`NewSubagentTools(runtime SubagentRuntime)`、`NewListTools(list)`、`NewLoadTools(load)`、`NewOutputSpill(baseDir)`。
- `ResolveRipgrepBinary() string`：解析随桌面应用打包的 `rg`（Windows 下 `rg.exe`）路径——优先定位当前可执行文件同级目录随包分发的 `rg` 二进制，开发期可回退至 `PATH` 中的 `rg`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Tool`（接口） | `Definition() ToolDefinition` / `NewArguments() any` / `Prepare(args any, env Environment) (PreparedCall, error)` | 两阶段工具协议：先严格解码并校验产出冻结的 `PreparedCall{ Input, Execute }`，审批后零二次解析直接执行 |
| 声明式能力接口 | `ReadOnlyTool` / `InitialExposure` / `ApprovalPolicy` / `DelegationPolicy` / `RolePolicy` / `PathArguments` | 声明工具只读性、初始直出/延迟、是否需审批、是否可委派给子代理、角色限制与路径参数规范化 |
| `ToolRegistry` | `Register` / `RegisterSystem` / `ReserveSystem` / `Get` / `Kind` / `ConfigurableTools` / `SystemTools(role)` | 区分可配置业务工具与不可禁用系统工具，向 `config` 与 `run` 提供只读视图 |
| `ToolSet` | `Tools() []Tool` / `Immediate() []ToolDefinition` / `Deferred() []ToolDefinition` / `FilterLoaded(names []string) []string` / `Resolve(name string, loaded []string) Tool` / `ValidateDelegation(names []string) ([]Tool, error)` | 维护单个 Agent 冻结的授权工具集：静态暴露初始直出与延迟工具定义（存在延迟工具时自动纳入 `list_tools`/`load_tools`）、按当前授权延迟集过滤本轮 `loaded` 列表、按名解析当前已可用工具（含 `list_tools`/`load_tools`）并校验子代理最小只读免审批委派子集 |
| `OutputSpill` | `SessionDir(sessionID string) string` / `BoundResult(sessionID string, result ToolResult, inlineBytes int) (ToolResult, error)` | 限制工具回执内联体积，超长正文流式落盘至当前会话私有临时目录并返回查阅路径 |

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`AgentRole`、`Failure`、`Error`）、`backend/internal/platform`（`path.go` 跨平台路径规范化与符号链接防逃逸）。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B5 模型参数校验 + B6 真实 OS 副作用前路径实检）。

## 4. 核心数据结构与状态不变量

- **工具清单与初始暴露矩阵（统一动词开头，保留经典短名 `bash`）**：
  - **可配置业务工具（`tools.json` 控制启停，未配置默认启用）**：
    - `read_file`：主/子可用、初始直出、只读、免审批、**可委派**；
    - `search_files`：主/子可用、初始直出、只读、免审批、**可委派**（基于随应用打包的 `ripgrep` / `rg`）；
    - `apply_patch`：仅主代理、初始直出、写入、受审批、不可委派；
    - `bash`：仅主代理、初始直出、命令执行、受审批、不可委派；
    - 未来扩展业务工具：默认延迟加载、默认串行、默认受审批、默认不可委派。
  - **系统内置元工具（不可在 `tools.json` 禁用、免审批、不可委派）**：
    - `list_tools`（只读）、`load_tools`（串行）：仅当本次 Run 存在至少 1 个延迟工具时自动暴露；子代理无延迟工具，因此自动隐藏。
  - **系统内置主子协作工具（不可在 `tools.json` 禁用、免审批、不可委派）**：
    - 主代理初始直出：`list_subagents`（只读，查当前主 Run 下运行与已结束的子代理实例状态）、`start_subagent`（默认 `delegate` 模板，显式校验最小只读授权，明确受主 Run 生命周期约束）、`wait_subagent`（`any|all`，单次最多 30s，直接返回阶段性与终态汇报）；
    - 主代理延迟加载：`list_subagent_definitions`（只读，查 `agents/*/AGENT.md` 可委派定义模板）、`cancel_subagent`（取消不再需要的活跃子代理）；
    - 子代理初始直出：`report_to_main`（向主代理提交阶段性纯文本进展，终态由子代理 `Run` 在结算时自动回流）。
- **两步冻结不变量**：模型 JSON 参数先通过严格解码与 `Prepare` 校验，冻结产出 `PreparedCall.Input` 与强类型执行闭包；审批界面展示的原文与批准后真实执行的参数为同一份冻结输入。
- **延迟加载原子不变量**：`load_tools` 整批原子校验传入名称，只要存在任一未注册、被禁用或超出当前 Agent 授权的工具名即整体报错拒绝，不部分加载；重复加载已直出或已加载工具幂等成功且只记录延迟工具名。
- **路径、转存与内置 `rg` 安全不变量**：
  - `read_file` 仅允许读取所属 `active` 项目目录或**当前会话私有**输出转存目录内的普通文件（返回明确的 UTF-8 字节 `offset`/`limit`/`size`/`nextOffset` 元数据）；
  - `search_files` 仅接收结构化参数（`pattern`、`path`、`glob`、`fixedStrings`、`ignoreCase`、`maxResults`），通过 `exec.CommandContext` 直接调用随包 `rg` 二进制（不经过 shell、严禁透传任意原生 CLI 标志以阻断 `--pre` 等命令执行开关），强制附加 `--no-follow`、`--color=never` 与 `--` 参数分隔，并经 `platform.ResolveInRoot` 锁死搜索路径位于所属 `active` 项目目录内；`rg` 退出码 `1` 归一为空匹配成功结果；
  - `rg` 各平台预编译二进制在 `backend/Taskfile.yml` 打包阶段按目标架构下载并校验 SHA256 随应用输出目录分发，不将预编译二进制提交入源码仓，也不在运行期从主程序自解压可执行文件；
  - `apply_patch` 统一处理 `/` 与 `\` 跨平台路径并防逃逸（新建或移动目标在目标尚不存在时，于本工具内沿父链定位最近已存在目录并经 `platform.ResolveInRoot` 实检）；`bash` 仅校验起始工作目录位于项目内，不提供 OS 级进程沙箱。

## 5. 关键流程与并发/异常边界

- **正常流程**：`B5 解码并归一化路径 -> Tool.Prepare 校验参数并冻结强类型输入 -> （主代理高风险工具经 approval 放行） -> PreparedCall.Execute 在 B6 实检真实路径/符号链接后执行 -> OutputSpill 截断超长输出并落盘返回查阅路径`。
- **并发与锁边界**：`ToolRegistry` 与 `ToolSet` 在装配/配置加载后完全只读无锁并发共享；每个 `Tool` 实例无可变调用状态，单次执行数据全部封装在 `PreparedCall` 闭包与 `Environment` 值拷贝中。
- **失败与取消边界**：
  - 参数非法返回 `invalid_tool_call`；工具未加载或越权返回 `tool_not_available`；执行失败（含随包 `rg` 缺失或异常退出）返回 `tool_execution_failed`；工具单次执行超时返回 `tool_timeout`（`bash` 超时同时交付已捕获的部分输出或转存路径，并标注 `SideEffect = true` 避免模型误重跑）；外部取消返回 `tool_interrupted`；
  - `search_files` 与 `bash` 均响应 `ctx` 取消与单次执行超时并在 `WaitDelay` 内回收子进程；`wait_subagent` 单次 30s 超时仅返回 `timed_out` 让主代理恢复决策，绝不自动取消子代理。

## 6. 代码落点

- 根路径：`backend/internal/tools/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（随桌面构建打包分发原生 `ripgrep` 提供只读 `search_files`，以结构化参数严格封装）**：相比依赖 `bash` 搜代码，单独的 `search_files` 具备只读、免审批、可并发与可委派给子代理四大能力；相比手写目录扫描引擎，直接随包分发 `rg`（置于安装包同级目录、构建期 SHA256 校验、不入 Git、不运行期自解压）零维护算法即可获得 `.gitignore` 与极速搜索体验，同时通过结构化白名单参数彻底隔离 `--pre` 等危险开关。
- **取舍 2（`list_subagents`、`start_subagent`、`wait_subagent` 初始直出，`list_subagent_definitions` 与 `cancel_subagent` 延迟加载，不设运行中指令插话工具）**：主代理启动子代理后通常紧接查状态或等待结果，三者直出避免额外加载往返；子代理保持一次性明确目标专注执行，需要改方向时直接取消重派，消除运行中插话与指令队列复杂度。
- **取舍 3（`Prepare -> PreparedCall` 两阶段冻结设计）**：强制在审批之前完成参数解码、默认值填充与结构校验，保证审批预览与实际执行严格一致且无二次解析，代价是新工具需按两阶段实现接口。
