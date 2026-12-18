---
id: design-memory
layer: module
access: read-only
covers: [REQ-MEM-01, REQ-MEM-02]
depends: [contract-error-protocol, contract-validation]
read_when: 开发或修改长期个人档案 profile.md、本地 Markdown 笔记存储或关键词记忆检索时读取。
---

# 长期记忆模块设计

## 1. 职责与非职责

- **负责**：管理 `~/.praxis/memory/` 下的核心档案 `profile.md` 与命名笔记 `notes/<slug>.md` 的安全读写、原子替换及全文关键词片段检索，并为主代理系统提示词提供稳定记忆片段。
- **不负责**：对话历史 JSONL 持久化（归 `design-storage`）、系统提示词整体拼装与模型上下文压缩（归 `design-daemon` 与 `design-context`）。

## 2. 对外接口

### 构造与装配依赖

- `memory.NewStore(dir string) *memory.Store`
  - 注入依赖：`dir`（数据根下的 `memory` 目录绝对路径）

### 方法清单

| 所属类型 | 方法签名 | 职责与边界 |
| --- | --- | --- |
| `Store` | `EnsureInitialized() error` | 确保 `memory/`、`memory/notes/` 与初始 `profile.md` 存在，不覆写已有内容 |
| `Store` | `ReadProfile() (string, error)` | 读取截断保护后的 `profile.md` 正文供提示词注入或工具查看 |
| `Store` | `WriteProfile(content string) error` | 校验体积与 UTF-8 后经同目录临时文件原子更新 `profile.md` |
| `Store` | `ReadNote(name string) (string, error)` | 校验安全笔记名后读取 `notes/<name>.md` |
| `Store` | `WriteNote(name, content string, appendMode bool) error` | 覆盖或追加写入指定命名笔记 |
| `Store` | `ListNotes() ([]NoteInfo, error)` | 按修改时间倒序列出全部已有笔记元信息 |
| `Store` | `Search(query string, limit int) ([]SearchMatch, error)` | 在 `profile.md` 与全部笔记中按大小写无关关键词检索并返回上下文片段 |

## 3. 依赖契约

- 消费的下层端口：`internal/platform`
- 遵守的共享契约：`contract-error-protocol`、`contract-validation`

## 4. 核心数据结构与状态不变量

- 目录布局固定为 `<root>/memory/profile.md` 与 `<root>/memory/notes/<slug>.md`。
- 笔记名严格限定为 ASCII 字母、数字、`-`、`_`（禁路径分隔符、`..` 与 Windows 保留名），杜绝路径穿越。
- 单文件体积上限 256 KiB；`profile.md` 注入提示词上限 16 KiB，防止记忆膨胀挤占模型上下文窗口。

## 5. 关键流程与并发/异常边界

- **正常流程**：写入 -> 同目录创建临时文件 -> 写入并 Sync -> 关闭 -> 原子替换目标文件。
- **并发与锁边界**：单把 `sync.Mutex` 串行化本存储内的读写，避免主代理与只读子代理并发读写撕裂文件。
- **失败与取消策略**：临时文件写入失败立即清理且不触碰原文件；目标笔记缺失返回 `generic.not_found`。

## 6. 代码落点

- 根路径：`backend/internal/memory`（具体文件清单见 `.architecture/directory.md`）

## 7. 关键取舍（前提与边界）

- **取舍 1（纯 Markdown 本地文件而非向量库）**：个人记忆规模在数百条级别，本地 Markdown 文件天然人类可读可手改、零外部依赖且跨重启零损坏风险，关键词上下文检索即可满足个人日常回忆。
