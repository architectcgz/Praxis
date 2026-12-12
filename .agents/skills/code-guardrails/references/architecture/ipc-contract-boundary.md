---
stage: architecture
scope: 已有权威生成绑定的跨端调用与事件契约，如 Praxis 的 Wails 3 桥接
triggers:
  - 实现 IPC/RPC 绑定调用、事件订阅或包装可取消的桥接请求
  - 绕过代码生成绑定手拼方法名路由、手抄平行 DTO 或按环境探测一刀切短路调用
rule: 消费端必须直接复用契约生成的强类型绑定与事件定义，保留取消语义并通过统一错误契约归约。
---

# 跨端 / RPC 契约单一真相源与桥接边界

## 根本错因

跨进程或跨端通信中，消费端一旦绕过契约生成产物手拼字符串路由、手抄一套平行 DTO，或用运行环境探测一刀切短路桥接调用，就会切断端到端编译期类型校验——服务端改名或改字段时消费端静默漂移、丢失请求取消传播能力，并破坏统一的错误归约协议。

## 适用边界

这里只检查桥接层是否丢失契约、事件类型或取消能力。业务链路何时响应取消见[取消边界](../logic/cancellation-boundaries.md)，错误载荷的归约和脱敏见[错误契约](../logic/error-protocol.md)。未采用代码生成的协议不能仅因缺少生成器判错。

## 审查要点

- **自动生成产物禁止手工编辑**：由 IDL / OpenAPI / 桥接生成器自动产出的客户端代码与类型定义严禁手改或伪造；服务端签名或事件契约变更后同步触发重生成。
- **契约单一真相源**：桥接调用层必须直接导入并复用生成函数、模型类型与已注册事件契约，严禁手拼字符串方法名路由或手抄与服务端重复的平行 DTO。
- **保留请求上下文与取消能力**：服务端入口显式接收请求取消上下文并通过受控错误编码机制输出脱敏错误码；客户端封装保留可取消承诺/取消令牌能力，不以运行环境探测一刀切短路桥接调用掩盖真实错误归约。

## 正反例对照

### 例 1：复用强类型生成契约并保留取消能力，拒绝手拼路由与平行 DTO

**[BAD] 手抄平行 DTO、手拼字符串方法名、一刀切环境短路且丢失请求取消能力**

```ts
type SessionDTO = { id: string; title: string } // 与服务端重复维护的平行 DTO

export async function openSession(id: string): Promise<SessionDTO | null> {
    if (!env.isHostAvailable()) return null // 一刀切短路，绕过统一错误归约
    return rpc.invokeByName('SessionService.OpenSession', id) // 字符串路由易静默漂移，且包装后丢失 cancel()
}
```

**[GOOD] 直接导入生成绑定与契约类型，保留取消能力与统一错误解包**

```ts
import * as SessionClient from './generated/sessionClient'
import type { OpenedSession } from './generated/models'

export function openSession(sessionId: string): CancellablePromise<OpenedSession> {
    return unwrapContractCall(() => SessionClient.OpenSession(sessionId))
}
```
