# 全局 Agent 规范索引

本目录沉淀个人跨项目通用的工程与编码规范。为控制上下文开销，**严格采用渐进式披露**：不要一次性通读全部文件，根据当前任务涉及的语言和主题按需查阅。

## 检索规则

1. 先判断当前任务涉及的语言（如 Go、TypeScript、Python）与主题（如错误处理、并发与生命周期、异步状态）。
2. 只进入对应语言子目录，按需读取与本次任务相关的规范文件。
3. 若任务跨越前后端或跨语言边界（如错误码同步、RPC/事件契约设计），同时读取两侧对应主题的规范文件。
4. 若当前项目自带更具体的本地规范，在遵守项目约束的前提下保持与下列通用底线一致。

## 规范索引

### `code-style/` — 通用编码规范

按语言分目录组织，按主题逐步扩充：

- `code-style/go/`（Go 通用编码规范）
  - `code-style/go/error-style.md`：Go 错误处理规范（诊断与展示分离、领域哨兵与纯数据结构体、`{ code, params? }` 白名单映射、全出口防线与双错并发）
  - `code-style/go/concurrency-style.md`：Go 并发与生命周期规范（5 步需求驱动分析、优先无锁与不可变快照、锁粒度与防 TOCTOU、结构化停机排空与上下文边界）
- `code-style/ts/`（TypeScript 通用编码规范）
  - `code-style/ts/error-style.md`：TypeScript 错误处理规范（`{ code, params? }` 边界归一化、精确解包、编译期穷尽码表、按码分支与反馈归属）
  - `code-style/ts/async-state-style.md`：TypeScript 异步状态与生命周期规范（最简 4 态加载模型、同步代次与 `AbortController`、轻量防重复提交、`useEffect` 边界与保活隐藏页门控）
- `code-style/py/`（Python 3.12+ 通用编码规范）
  - `code-style/py/error-style.md`：Python 错误处理规范（浅异常继承树与 `StrEnum`、`from exc`/`add_note` 异常链、`asyncio` 取消与 `ExceptionGroup`、全出口白名单映射）
  - `code-style/py/concurrency-style.md`：Python 并发与生命周期规范（需求分析与事件循环原子性、`TaskGroup` 与后台任务强引用集合、`asyncio.Lock`/`to_thread`/`timeout` 与 `lifespan` 资源托管）
