# Python 并发与生命周期规范（Python 3.12+）

本文约定 Python 3.12+ 项目的通用并发设计与资源生命周期准则。先按业务场景判断是否需要并发控制与锁，再在 `asyncio` 协作并发与同步线程桥接中选择最克制的实现。

---

## 1. 动手前的 5 步需求分析

1. **先分清任务性质与并发场景**
   - **纯内存同步逻辑 / 单协程顺序流程**：单线程事件循环中，**不跨越 `await` 的内存读写天然原子，不需要加锁**；
   - **异步 I/O 并发**（HTTP、数据库、文件流）：使用 `asyncio` 协程并发；
   - **阻塞型同步库或重 CPU 计算**：不能直接塞进协程，需卸载到线程池（`asyncio.to_thread`）或进程池。
2. **判断是否真的需要锁，优先无锁设计**
   - 能按请求/任务隔离不可变快照的，直接独立持有，不共享可变状态；
   - 能靠数据库唯一约束/事务、文件 `O_CREAT | O_EXCL` 保证原子性的，直接交给底层；
   - 仅当多个协程需要**跨越 `await`** 协调同一资源的互斥状态跃迁时，才引入 `asyncio.Lock`。
3. **确定同步粒度与所有权**
   - 互斥锁与状态标记归资源唯一所有者维护，不拆散在多个调用入口；
   - 不把无关实体放进同一把全局锁，也不在锁内长时间阻塞等待无关操作。
4. **按场景选对 Python 3.12 原语**
   - 并行子任务汇合 → `asyncio.TaskGroup`；
   - 受控并发度限流 → `asyncio.Semaphore`；
   - 跨 `await` 的同资源互斥 → `asyncio.Lock`（**严禁在协程内持 `threading.Lock` 跨 `await`**）；
   - 超时控制 → `asyncio.timeout(seconds)`；
   - 同步阻塞库桥接 → `asyncio.to_thread(...)`。
5. **验证生命周期闭合**
   - 所有后台任务都有强引用、取消路径与停机等待汇合；
   - 清理代码位于 `try/finally` 或 `AsyncExitStack` / `lifespan`；
   - `asyncio.CancelledError` 清理完成后必须重新抛出。

---

## 2. 标准代码范式

### 2.1 短并发用 `TaskGroup`，后台任务必须保强引用与停机排空

Python 中未保存强引用的 `asyncio.create_task(...)` 可能在运行中途被 GC 静默回收。凡是脱离当前作用域的后台任务，必须由所有者统一托管：

```python
import asyncio
from collections.abc import Coroutine
from typing import Any


# (1) 短生命周期并行任务：自动取消传播与异常汇合
async def load_overview(user_id: str) -> tuple[Profile, list[Item]]:
    async with asyncio.TaskGroup() as tg:
        profile_task = tg.create_task(fetch_profile(user_id))
        items_task = tg.create_task(fetch_items(user_id))
    return profile_task.result(), items_task.result()


# (2) 长生命周期后台任务：强引用防 GC + 停机统一排空
class BackgroundTasks:
    def __init__(self) -> None:
        self._tasks: set[asyncio.Task[Any]] = set()
        self._closed = False

    def spawn(self, coro: Coroutine[Any, Any, Any]) -> asyncio.Task[Any]:
        if self._closed:
            coro.close()
            raise RuntimeError("background task manager is closed")
        task = asyncio.create_task(coro)
        self._tasks.add(task)
        task.add_done_callback(self._tasks.discard)
        return task

    async def shutdown(self, timeout: float = 5.0) -> None:
        self._closed = True
        pending = list(self._tasks)
        for task in pending:
            task.cancel()
        if pending:
            async with asyncio.timeout(timeout):
                await asyncio.gather(*pending, return_exceptions=True)
```

### 2.2 跨 `await` 的状态互斥、卸载阻塞 I/O 与防 TOCTOU

需要覆盖“等旧实例退出 → 删持久化 → 删内存表”的跨 `await` 流程时，用状态标记保护准入，释放锁后执行异步 I/O，最后只移除最初捕获的实例：

```python
async def delete_item(manager: Manager, item_id: str) -> None:
    async with manager.lock:
        if item_id in manager.closing:
            raise ConflictError()
        manager.closing.add(item_id)
        captured = manager.items.get(item_id)

    try:
        if captured is not None:
            async with asyncio.timeout(3.0):
                await captured.close()
        # 同步阻塞存储调用必须卸载到线程，严禁阻塞事件循环。
        await asyncio.to_thread(manager.sync_store.delete, item_id)
    except asyncio.CancelledError:
        # 清理完成后必须裸 raise，不得吞掉取消信号。
        raise
    finally:
        async with manager.lock:
            if manager.items.get(item_id) is captured:
                manager.items.pop(item_id, None)
            manager.closing.discard(item_id)
```

### 2.3 受控并发度与超时（`Semaphore` + `asyncio.timeout`）

```python
async def fetch_all(urls: list[str], client: httpx.AsyncClient, limit: int = 8) -> list[bytes]:
    sem = asyncio.Semaphore(limit)

    async def fetch_one(url: str) -> bytes:
        async with sem, asyncio.timeout(10.0):
            resp = await client.get(url)
            resp.raise_for_status()
            return resp.content

    async with asyncio.TaskGroup() as tg:
        tasks = [tg.create_task(fetch_one(url)) for url in urls]
    return [t.result() for t in tasks]
```

### 2.4 长生命周期资源绑定 `AsyncExitStack` / `lifespan`

HTTP 客户端、数据库连接池、后台任务管理器必须绑定到应用/服务生命周期统一创建与排空关闭，不按次请求随手新建不关，也不维护无界缓存：

```python
from contextlib import AsyncExitStack, asynccontextmanager
import httpx


@asynccontextmanager
async def app_lifespan():
    async with AsyncExitStack() as stack:
        http_client = await stack.enter_async_context(httpx.AsyncClient(timeout=10.0))
        tasks = BackgroundTasks()
        stack.push_async_callback(tasks.shutdown)
        yield AppResources(http_client=http_client, tasks=tasks)
```

---

## 3. 明确禁止的反模式

- **在协程内阻塞事件循环**：禁止在 `async def` 中调用 `time.sleep`、同步网络库或重型同步磁盘/CPU 操作。
- **在协程内持 `threading.Lock` 跨 `await`**：会直接导致整个事件循环死锁。
- **不保存引用的 `asyncio.create_task(...)`**：会导致任务被 GC 中途销毁或变成停机时无法等待的孤儿任务。
- **吞掉 `asyncio.CancelledError` 或滥用 `asyncio.shield`**：忽略取消或屏蔽取消却不跟踪完成，会导致停机挂死与任务泄露。

---

## 4. 编码与评审自检清单

- [ ] 不跨 `await` 的内存操作是否保持无锁，仅在真正需要跨 `await` 协调同一资源时才使用 `asyncio.Lock`？
- [ ] 是否存在协程内直接调用同步阻塞 I/O 或持 `threading.Lock` 跨 `await` 的情况？
- [ ] 所有并发子任务是否使用 `TaskGroup`，后台任务是否保存在强引用集合并在停机时排空？
- [ ] 捕获 `asyncio.CancelledError` 做清理后是否全部重新 `raise`，超时是否使用 `asyncio.timeout`？
- [ ] HTTP 客户端、连接池等长生命周期资源是否全部绑定到 `lifespan` / `AsyncExitStack` 并保证幂等释放？
