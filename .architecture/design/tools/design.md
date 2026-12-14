---
id: design-tools
layer: module
access: read-only
covers: [REQ-TOOL-01, REQ-TOOL-02, REQ-COLLAB-01, REQ-COLLAB-02]
depends: [contract-error-protocol, contract-validation, design-core]
read_when: 开发或修改工具接口、注册表、授权工具集 ToolSet 与延迟加载（list_tools/load_tools）、内置目录与终端工具、主子协作工具或超长输出转存时读取。
---

# 工具体系与延迟加载（`tools`）设计

## 1. 职责与非职责

- **负责**：
  - 定义 Provider 中立的工具接口 `Tool`、`ToolDefinition`、`PreparedCall`、结构化 `ToolResult` 与准备/解析阶段轻量业务错误 `*CallError`，严格拆分“参数解码与冻结准备（B5）”与“真实执行（B6）”两阶段。
  - 维护启动期冻结的全局 `ToolRegistry`，按宿主机实际可用能力注册内置业务工具并向运行与压缩路径提供按 Agent 角色筛选的只读工具列表。
  - 实现授权工具集 `ToolSet`、只读工具目录视图 `ToolCatalog`（`ToolDescriptor` / `DescribeToolSet` / `SubagentDescriptors`）与按需延迟加载元工具（`list_tools` / `load_tools`），在当前 Agent 授权子集内提供初始/延迟目录视图、已加载工具过滤、带精准不可用原因的按名解析、原子加载与最小权限委派校验。
  - 实现核心内置工具（`read_file`、`search_files`、`apply_patch`、`bash`、`powershell`）、动词开头的主子协作工具（`list_subagents`、`start_subagent`、`wait_subagent`、`list_subagent_definitions`、`cancel_subagent`、`report_to_main`）以及超长输出流式截断转存（`OutputSpill`）。
- **不负责**：
  - 不提供配置文件级工具启停开关（安全控制归属 `run/approval` 与主子角色隔离）。
  - 不承担审批策略裁决、人工挂起或 `auto` 风险审核（归属 `run/approval`，仅由主代理绑定）。
  - 不负责单轮工具批次并发调度或 Hook 触发（归属 `run/toolexecution`），也不负责业务事件推送（归属 `run`）。
  - 不提供操作系统级进程沙箱或外部动态插件市场；不读写会话 JSONL 历史。

## 2. 对外接口

### 构造与装配依赖

- `NewRegistry() *ToolRegistry`：启动期注册当前宿主机可用的内置业务工具，装配完成后只读共享。
- `NewToolSet(authorized []Tool) *ToolSet`：按冻结授权工具列表构造只读 `ToolSet`，存在延迟工具时自动挂载 `list_tools` / `load_tools`。
- `DescribeToolSet(business []Tool, extra []ToolDescriptor) ToolCatalog`：按授权业务工具与附加只读描述符构造不含执行句柄的只读工具目录视图，与 `NewToolSet` 共享首轮可见/延迟加载划分及已加载过滤逻辑。
- `NewOutputSpill(baseDir string) OutputSpill`：构造基于临时根目录的会话私有输出转存管理器。
- 内置工具工厂与元信息：`NewReadFile()`、`NewSearchFiles(rgPath)`、`NewApplyPatch()`、`NewBash(shell)`、`NewPowerShell(spec PowerShellSpec, exposeInitially bool)`、`NewSubagentTools(host SubagentRuntime)`、`SubagentDescriptors(role core.AgentRole)`；各工具内置读写/超时/补丁护栏常量，并共享包级常量 `InlineResultBytes`（50 KiB）。
- `ResolveRipgrepBinary() string`：解析随桌面应用打包的 `rg`（Windows 下 `rg.exe`）路径——优先定位当前可执行文件同级目录随包分发的 `rg` 二进制，开发期可回退至 `PATH` 中的 `rg`。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Tool`（接口） | `Definition() ToolDefinition` | 返回只读共享的工具元数据定义（名称、描述、JSON Schema） |
| `Tool`（接口） | `NewArguments() any` | 返回带业务默认值的独立非 nil 参数结构体指针，供编排层严格解码 |
| `Tool`（接口） | `Prepare(args any, env Environment) (PreparedCall, *CallError)` | 校验已解码参数、规范化路径并冻结 `PreparedCall{Input, Execute}`，不得产生副作用；失败直接返回结构化 `*CallError` |
| `ToolRegistry` | `Register(candidate Tool)` | 启动期注册当前宿主机可用的内置业务工具；重名直接 `panic` |
| `ToolRegistry` | `ToolsForRole(role core.AgentRole) []Tool` | 按名称升序返回适用于指定 Agent 角色的已注册业务工具列表，供运行与主动压缩构造工具集 |
| `ToolCatalog` | `FilterLoaded(names []string) []string` | 按当前目录的延迟工具集合过滤历史已加载工具名，返回去重升序列表 |
| `ToolSet` | `Immediate() []ToolDefinition` | 返回首轮直出工具定义（存在延迟工具时自动包含 `list_tools` 与 `load_tools`） |
| `ToolSet` | `Deferred() []ToolDefinition` | 返回本授权集内需经 `load_tools` 按需加载的延迟工具定义列表 |
| `ToolSet` | `FilterLoaded(names []string) []string` | 委托内部 `ToolCatalog` 过滤历史已加载工具名，返回去重升序列表 |
| `ToolSet` | `Resolve(name string, loaded []string) (Tool, *CallError)` | 按名与本轮已加载列表解析可用工具；不可用时按当前上下文精准返回 `tool_not_available`（区分 `reason: "not_loaded"` 与无发现工具上下文） |
| `ToolSet` | `ValidateDelegation(names []string) ([]Tool, *CallError)` | 校验子代理最小只读免审批委派子集，去重升序返回共享工具实例；越权或不可委派直接返回 `*CallError` |
| `SubagentRuntime`（接口） | `ListSubagents() []SubagentInfo` | 返回当前主 Run 全部活跃与已结束子代理的状态摘要（无错且非 nil） |
| `SubagentRuntime`（接口） | `ListSubagentDefinitions() []SubagentDefinition` | 返回当前可委派子代理模板的身份摘要（无错且非 nil） |
| `SubagentRuntime`（接口） | `StartSubagent(ctx context.Context, callID string, assignment SubagentAssignment) (SubagentStartedResult, error)` | 启动受当前主 Run 生命周期约束的隔离只读子代理，关联发起调用 `callID` |
| `SubagentRuntime`（接口） | `WaitSubagents(ctx context.Context, agentIDs []string, waitAll bool) ([]SubagentReport, error)` | 等待目标子代理产出阶段性进展或终态汇报，单次超时或全部结束无新汇报由调用方收口 |
| `SubagentRuntime`（接口） | `CancelSubagent(agentID string) bool` | 请求取消指定活跃子代理；目标不存在或已非活跃返回 `false` |
| `SubagentRuntime`（接口） | `ReportToMain(ctx context.Context, agentID, runID, text string) error` | 由指定子代理实例向所属主代理提交阶段性纯文本进展 |
| `OutputSpill` | `SessionDir(sessionID string) string` | 返回指定会话私有的工具输出转存目录路径 |
| `OutputSpill` | `BoundResult(sessionID string, result ToolResult) ToolResult` | 按 `InlineResultBytes` 限制工具回执内联体积，超长正文落盘并返回查阅路径；转存失败直接产出带勿重跑提示的 `tool_output_save_failed` 回执 |
| `tools` | `SubagentDescriptors(role core.AgentRole) []ToolDescriptor` | 返回适用于指定角色的主子协作工具只读描述符，与 `NewSubagentTools` 共享同一套定义元信息 |
| `tools` | `DescribeToolSet(business []Tool, extra []ToolDescriptor) ToolCatalog` | 基于业务工具与只读描述符构造不含执行句柄的 `ToolCatalog`，供上下文压缩预算估算复用 |

> 声明式能力接口：`ReadOnlyTool`、`InitialExposure`、`ApprovalPolicy`、`DelegationPolicy`、`RolePolicy` 及对应包级查询辅助 `IsReadOnly`、`ExposeInitially`、`RequiresApproval`、`IsDelegatable`、`AppliesToRole` 供泛型适配器 `Function[Arguments]` 与调用方查询。

## 3. 依赖契约

- 消费的下层端口：`backend/core`（`AgentRole`、`Failure`、`Error`、`ToolInterruptReason`）、`backend/internal/platform`（跨平台路径规范化与路径键）。
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`（B5 模型参数校验 + B6 真实 OS 副作用前路径实检）。

## 4. 核心数据结构与状态不变量

- **单通道工具执行回执不变量**：
  - `PreparedCall.Execute func(context.Context) ToolResult` 始终返回完整 `ToolResult`（含 `Text`、`Error *core.Failure`、`Cause error`、`LoadedTools []string`），所有工具级可恢复失败、超时、转存失败与外层取消均由工具自身收口，不额外返回 `error`；
  - `ToolResult.Text` 与 `CallError.Message` 仅包含面向模型的安全可操作文案；`Cause` 仅用于内部 Hook 与诊断观察，绝不透给模型、历史或前端。
- **工具清单与初始暴露矩阵（统一动词开头，保留经典短名 `bash` 与 `powershell`）**：
  - **内置业务工具（随宿主可用性自动注册，不可配置禁用）**：
    - `read_file`：主/子可用、初始直出、只读、免审批、**可委派**；
    - `search_files`：主/子可用、初始直出、只读、免审批、**可委派**（基于随应用打包的 `ripgrep` / `rg`）；
    - `apply_patch`：仅主代理、初始直出、写入、受审批、不可委派；
    - `bash`：仅主代理、探测到可用 Bash 时注册并初始直出、命令执行、受审批、不可委派；
    - `powershell`：仅主代理、仅 Windows 探测到 `pwsh`（7+）或 `powershell.exe`（5.1）时注册、命令执行、受审批、不可委派；宿主机同时存在 `bash` 时延迟加载，缺失 `bash` 时自动升级为初始直出；
    - 未来扩展业务工具：默认延迟加载、默认串行、默认受审批、默认不可委派。
  - **系统内置元工具（免审批、不可委派）**：
    - `list_tools`（只读）、`load_tools`（串行）：仅当本次 Run 存在至少 1 个延迟工具时自动暴露；子代理无延迟工具，因此自动隐藏。
  - **系统内置主子协作工具（免审批、不可委派）**：
    - 主代理初始直出：`list_subagents`（只读）、`start_subagent`（默认 `delegate` 模板，显式校验最小只读授权，受主 Run 生命周期约束）、`wait_subagent`（`any|all`，单次最多 30s，直接返回阶段性与终态汇报）；
    - 主代理延迟加载：`list_subagent_definitions`（只读）、`cancel_subagent`（取消不再需要的活跃子代理）；
    - 子代理初始直出：`report_to_main`（向主代理提交阶段性纯文本进展，终态由子代理 `Run` 在结算时自动回流）。
- **两步冻结不变量**：模型 JSON 参数先通过严格解码与 `Prepare` 校验，冻结产出 `PreparedCall.Input` 与强类型执行闭包；审批界面展示的原文与批准后真实执行的参数为同一份冻结输入。
- **延迟加载原子与上下文感知解析不变量**：
  - `load_tools` 整批原子校验传入名称，只要存在任一未注册或超出当前 Agent 授权的工具名即整体返回 `*CallError` 拒绝，不部分加载；重复加载已直出或已加载工具幂等成功且只记录延迟工具名；
  - `ToolSet.Resolve` 对已授权但未加载的延迟工具明确返回 `reason: "not_loaded"` 并引导调用 `load_tools`；对其他不可用工具仅在存在发现元工具时提示 `list_tools`，在子代理等无发现工具上下文中仅告知当前上下文不可用。
- **路径、转存、内置 `rg` 与本地命令执行不变量**：
  - 全部内置文件与命令工具（`read_file`、`search_files`、`apply_patch`、`bash`、`powershell`）在准备阶段通过 `platform.NormalizePath(env.ProjectPath, path)` 将相对路径默认锚定至所属项目根目录，同时允许传入任意本机绝对路径或跨目录路径；
  - `read_file` 读取任意可访问本地普通 UTF-8 文件（含项目文件、当前会话输出转存文件与项目外文件，遵循符号链接），支持互斥的 1 基行号区间（`startLine`/`endLine`）与 0 基 UTF-8 字节偏移（`offset`）两种定位模式，并分别返回独立的按行结果（`startLine`/`endLine`/`size`/`content`/`nextLine`，仅单行超限时给 `nextOffset`）与字节结果（`offset`/`size`/`content`/`nextOffset`）；
  - `search_files` 仅接收结构化参数（`pattern`、`path`、`glob`、`fixedStrings`、`ignoreCase`、`maxResults`），通过 `exec.CommandContext` 直接调用随包 `rg` 二进制（不经过 shell、严禁透传任意原生 CLI 标志以阻断 `--pre` 等命令执行开关），强制附加 `--json`、`--no-follow`、`--no-require-git`、`--color=never`、`--max-filesize` 与 `--` 参数分隔；命中项目内文件返回相对路径，命中项目外文件返回规范化绝对路径；`rg` 退出码 `1` 归一为空匹配成功结果，退出码 `2` 但已收集有效匹配时保留匹配结果；
  - `rg` 各平台预编译二进制在 `backend/Taskfile.yml` 打包阶段按目标架构下载并校验 SHA256 随应用输出目录分发，不将预编译二进制提交入源码仓，也不在运行期从主程序自解压可执行文件；
  - `apply_patch` 支持相对或绝对目标目录 `path` 及补丁头中的相对/绝对文件路径，写入前核验目标文件形态与父链可创建性；
  - `bash` 与 `powershell` 共用统一参数结构（`command`/`path`/`timeout`）、起始工作目录实检、超时/取消与超长输出流式落盘 JSON 契约，不限制路径也不提供 OS 级进程沙箱：`bash` 通过 `--noprofile --norc -c <command>` 执行（单次命令上限 128 KiB）；`powershell` 直接通过 `-NoProfile -NonInteractive -Command <command>` 原样执行（单次命令上限 24 KiB，绝不篡改用户命令或写临时脚本），在工具描述中按探测到的版本（PowerShell 7+ 或 Windows PowerShell 5.1）给出准确语法与编码提示，并在 Windows 输出管道写入前按行执行 UTF-8 兜底解码（合法 UTF-8 行直通，非法 UTF-8 行按系统控制台/OEM/ANSI 代码页经 Win32 API 转为 UTF-8），保证内联输出与超长转存文件均合法 UTF-8 且可被 `read_file` 无障碍续读；Linux 侧输出直通零额外编码开销。

## 5. 关键流程与并发/异常边界

- **正常流程**：`B5 严格解码 -> Tool.Prepare 归一化路径、校验参数并冻结强类型输入 -> （主代理高风险工具经 approval 放行） -> PreparedCall.Execute 实检目标存在性与文件/目录类型后执行并返回 ToolResult -> OutputSpill.BoundResult 截断超长输出并落盘返回查阅路径`。
- **并发与锁边界**：`ToolRegistry` 与 `ToolSet` 在装配后完全只读无锁并发共享；每个 `Tool` 实例无可变调用状态，单次执行数据全部封装在 `PreparedCall` 闭包与 `Environment` 值拷贝中。
- **失败与取消边界**：
  - 参数非法返回 `invalid_tool_call`；工具未加载、未注册或越权返回 `tool_not_available`；执行失败（含随包 `rg` 缺失、命令进程启动失败或子代理注册故障）返回 `tool_execution_failed`；工具单次执行超时返回 `tool_timeout`（`bash` 与 `powershell` 超时同时在结构化 JSON 中交付已捕获的部分输出或转存路径及 `timedOut: true`）；超长输出转存失败返回带勿重跑提示的 `tool_output_save_failed`；
  - 外部 `ctx` 取消优先收口为 `tool_interrupted{reason:"canceled"}`（含 `start_subagent`、`report_to_main`、`wait_subagent`、`apply_patch` 准备阶段与命令子进程）；`search_files`、`bash` 与 `powershell` 均在 `WaitDelay` 内回收子进程；`wait_subagent` 单次 30s 超时仅返回 `timed_out` 让主代理恢复决策，绝不自动取消子代理。

## 6. 代码落点

- 根路径：`backend/internal/tools/`（具体文件清单与职责映射统一以 `.architecture/directory.md` 为准）。

## 7. 关键取舍（前提与边界）

- **取舍 1（随桌面构建打包分发原生 `ripgrep` 提供只读 `search_files`，以结构化参数严格封装）**：相比依赖命令行工具搜代码，单独的 `search_files` 具备只读、免审批、可并发与可委派给子代理四大能力；通过结构化白名单参数彻底隔离 `--pre` 等危险开关。
- **取舍 2（Windows 双终端工具分级暴露与原样命令执行 + 输出端 UTF-8 兜底）**：Windows 上有 Git Bash 时优先直出 `bash` 并将 `powershell` 延迟加载，未安装 Git 时自动直出 `powershell` 保证开箱可用；执行 PowerShell 时直接传 `-Command` 原样运行而不隐式注入前置代码或落盘临时脚本，配合描述中的版本语法提示与 Windows 输出行级 UTF-8 兜底解码，同时兼顾冻结审批一致性、报错行号保真与 `read_file` UTF-8 续读兼容。
- **取舍 3（`Prepare -> *CallError` 与 `Execute -> ToolResult` 窄契约收口）**：强制在审批之前完成参数解码、默认值填充与结构校验并冻结输入；同时将工具级全部失败收敛为明确结构化值，避免上层编排层承担类型断言与错误归约职责。
