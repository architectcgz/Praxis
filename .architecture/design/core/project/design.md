---
id: design-project
layer: module
access: read-only
covers: [REQ-WS-01, REQ-WS-02, REQ-WS-03, REQ-EXEC-01]
depends: [contract-validation, contract-error-protocol, design-core, design-session]
read_when: 项目按需实例化、归档区与重新启用、项目内会话注册和删除互斥时读取。
---

# 项目运行实体与会话注册（`project`）设计

## 1. 职责与非职责

- 项目拥有 `map[string]*session.Session`，提供项目身份、固定工作目录与共享启用状态。各项目独立管理会话，多页签不共享会话数据。
- SDK 持有项目实例、处理元数据与跨模块编排；本模块不加载全量目录，不调度任务，不直接访问 SQLite 或主机接口。

## 2. 对外接口

### 构造与装配依赖

- SDK 在首次显式打开所属会话时用可信 `core.Project` 构造实例。注册表按项目 ID 发布唯一实例；最后一个页签关闭也不回收，直到项目删除成功或应用退出。
- `*project.Project` 满足消费方 `session.Project`，不要求 session 反向导入。

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `project` | `New(meta core.Project) *Project` | 只保留运行需要的身份、路径与共享状态 |
| `Project` | `ID() string` | 稳定项目标识 |
| `Project` | `Path() string` | 规范化的不可变目录 |
| `Project` | `Active() bool` | 读取内存启用状态，不做文件或数据库查询 |
| `Project` | `SetState(state core.ProjectState)` | SDK 写库成功后同步共享状态 |
| `Project` | `Register(sess *session.Session) error` | 按会话 ID 排他登记，已占用时拒绝替换 |
| `Project` | `Session(id string) (*session.Session, bool)` | 只查本项目，不自动打开 |
| `Project` | `Remove(sess *session.Session)` | 只移除原实例，防止误删同 ID 的新实例 |
| `Project` | `Sessions() []*session.Session` | 锁内复制注册表快照供退出遍历 |
| `Project` | `HasSessions() bool` | 在 SDK 项目操作准入保护下检查任意会话占位 |

## 3. 依赖契约

- 单向依赖 `design-session` 与 `design-core`。遵守 `contract-validation`、`contract-error-protocol`。项目级准入由 `design-sdk` 编排。

## 4. 核心数据结构与状态不变量

- 持久状态只有 `active` 和 `archived`。`Project.mu` 仅保护项目状态与注册表；取出实例后释放锁，再请求 Session 准入。不得持锁访问数据库、等待装载或调用停运逻辑。
- 目录查询、创建项目、项目改名、创建会话记录、删除未打开会话都不要求实例化 Project。SDK 负责尚无运行实体时的项目级互斥和删除占位。
- ProjectID 和 SessionID 联合定位请求，SessionID 仍全局唯一。项目名、列表排序及标题以 SQLite 为准，不在运行实体中复制目录。

## 5. 关键流程与并发/异常边界

### 注册与访问

1. SDK 取得该项目的注册准入，拒绝与归档、删除交错。查会话及其项目归属；首次加载项目时与同项目并发打开复用同一发布结果，不发布过期的项目状态。
2. 构造 opening 实例并排他登记，再结束注册准入。冷加载在锁外进行。重复 Open 直接冲突；运行期查找只返回本项目实例，是否可用由 Session 原子判定。
3. `closing`、`deleting` 实例保留至对应流程结束。注销按指针身份匹配。SDK 退出先排空已接纳操作，再枚举各项目及会话。

### 状态变更

- `active -> archived` 或删除：SDK 必须先排除新注册及在途注册，再确认本项目无会话、无未打开会话的删除占位。四种会话状态均阻止操作，返回 `request.conflict`，不代用户停运。
- `archived -> active`：允许已打开只读页签。SDK 先提交持久化，再发布共享启用状态，最后返回；失败保持原状态。所有所属 Session 直接观察同一状态，不逐页签更新后端副本。
- 归档允许打开和回看，拒绝新建、提交和修改审批覆盖。关闭和删除仍按各自流程办理。项目级删除部分失败保留归档状态，释放临时准入限制。

## 6. 代码落点

- 根路径：`backend/internal/core/project/`。文件清单与职责见 `.architecture/directory.md`。

## 7. 关键取舍（前提与边界）

- 按项目隔离注册表，可直接判定是否为空，无全局会话反向索引。代价是外部必须同时提供项目和会话身份。
- 运行实体按需常驻，只共享动态启用状态。列表查询不导致所有项目驻留。
