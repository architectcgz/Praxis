## AGENTS.md 修改约束

- 默认不修改本项目的任何 `AGENTS.md`，包括根目录与各子目录；只有用户明确要求时才允许修改。代码变更、重构或文档同步不构成修改授权。

## 文档与输出约束

- 架构文档和代码只描述目标状态，不保留任何旧文档或“为什么不用旧方案”的历史说明。
- 禁止做出优化后自动创建优化总结文档。

## 代码规范

- 代码组织、边界校验、并发与锁边界、术语一致性、中文注释、Go 复合字面量换行及常见反模式遵守 [`code-style.md`](code-style.md)。
- 方法、接口、类型、字段和文件应直接按实际业务语义、领域概念和真实职责命名；禁止使用 CQRS 等抽象架构或模式术语命名，例如用 `Command`、`Query` 泛指读写操作、控制方法或结构，避免架构黑话导致语义模糊或与业务概念撞词。

## 开发服务启动约定

- 禁止自动启动开发服务，包括 `npm run dev`、Vite、`npm run preview` 和会启动前端服务的 `wails dev`。
- 新会话、代码修改、调试、截图和测试均不构成启动服务的授权；只有用户明确要求时才允许启动。
- 验证使用构建、静态检查、人工回归或已有服务；不保留测试文件，不新增或运行自动化测试。必须新启动服务才能验证时，先说明原因并征得用户同意。
- 用户授权启动后，先检查已有进程和端口，不重复启动；临时验证结束后关闭本次启动的服务，除非用户明确要求保留。

## 前端版本

- React 版本、API 和 Hooks 写法遵守 [`frontend/AGENTS.md`](frontend/AGENTS.md)；版本变更必须同步 `frontend/package.json` 和 `frontend/package-lock.json`。

## Wails 3 绑定与事件约定

- 前端绑定目录 `frontend/bindings/` 由 `backend/` 目录执行 `wails3 generate bindings -ts -i -d ../frontend/bindings`（或 `task bindings`）全自动生成，严禁手工编辑或伪造生成产物。
- `frontend/src/api/` 必须直接导入并复用 `frontend/bindings/` 生成的强类型调用函数、模型接口与注册事件类型；严禁手拼 `Call.ByName` / `Call.Call({ methodName })` 字符串路由，严禁手抄一套与 Go 重复的平行 DTO。
- Go 侧 Wails 绑定方法首个参数显式声明 `ctx context.Context`（由 Wails 3 自动注入单次请求取消上下文且对前端隐藏），直接返回标准 `(T, error)` / `error`；每个绑定服务均通过 `application.NewServiceWithOptions(..., application.ServiceOptions{ MarshalError: ... })` 编码受控 `{ code, params? }` 写入 `RuntimeError.cause`（同时确保 `Error()` 仅输出脱敏安全码）；前端保留 `CancellablePromise` 取消能力，不以 `System.IsDesktop()` 一刀切短路桥接调用。
- 桌面实时业务事件通过 `application.RegisterEvent[SessionEventEnvelope]("praxis:session_event")` 注册为单一静态强类型事件，由生成器自动产出前端事件类型并按 `sessionId` 路由。

## 架构文档索引

- 总路由表：[`.architecture/INDEX.md`](.architecture/INDEX.md)（只读，含需求与模块设计地图）
- 目录架构：[`.architecture/directory.md`](.architecture/directory.md)（可维护，代码 <-> 设计 <-> 需求三向映射与核心目录树；仅结构变动时同步更新）
- 需求完成度：[`.architecture/progress.md`](.architecture/progress.md)（可维护，仅按 `REQ-xxx` 更新完成度）
- 杂项资料：`.architecture/misc/`（存放第三方 SDK、测试样本等非规范杂项，默认不扫描，仅在显式指定时读取）
- 经验教训：`.architecture/lessons/`（通用、无链接的复盘记录，默认不扫描，禁止 Agent 擅自修改；当用户明确要求总结或记录经验教训时，应当通过全局 `architecture-docs` Skill 的 `scripts/add_lesson.py` 写入，而不是拒绝修改）
- 遵循渐进式披露：从需求出发先查 `INDEX.md` + `progress.md`，从代码出发先查 `directory.md`，仅加载本次任务涉及的需求、模块设计与依赖契约；除 `progress.md` 与 `directory.md` 外其余架构文档均为只读，经用户明确要求新增或修订需求域、契约、模块设计或总结记录教训时须严格遵循全局 `architecture-docs` Skill 规范。
