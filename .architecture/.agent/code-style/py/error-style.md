# Python 错误处理规范（Python 3.12+）

本文约定 Python 3.12+ 项目的通用错误处理准则，覆盖 Web/API 服务、异步 `asyncio` 任务、工具回调与 CLI 等常见场景。核心底线与 Go/TypeScript 保持一致：**异常文本与堆栈只给日志和开发者，对外统一走白名单映射**。

---

## 1. 核心原则：诊断与展示分离

任何跨边界错误必须区分三类信息，**不得互相替代**：

| 维度 | 职责 | 消费方 | 约束 |
|---|---|---|---|
| **稳定错误码（`ErrorCode`）** | 稳定的机读分类 | 程序分支、重试策略、前端/调用方兜底文案 | 使用 `StrEnum` 收敛定义，按处理或排障差异区分，不按文件机械拆分 |
| **受控结构化参数 / 边界文案** | 帮助终端用户定位问题 | HTTP/SSE 响应、异步回执、CLI 提示 | 仅由白名单边界基于受控字段生成或透传，领域异常不写 UI 句子 |
| **异常链与堆栈（`traceback` / `__cause__` / `__notes__`）** | 完整技术上下文与根因 | 服务端日志与开发者排障 | 仅用于日志，**严禁直接返回给外部** |

---

## 2. 领域异常建模：浅继承树 + `StrEnum` + 纯数据字段

- **唯一应用根异常**：应用或库定义唯一公共基类 `class AppError(Exception)`，**严禁直接继承 `BaseException`**（防止误捕或混淆 `KeyboardInterrupt`、`SystemExit`、`asyncio.CancelledError`）。
- **浅层克制继承（最多 2–3 层）**：只有当调用方需要 `except SpecificError:` 走不同处理分支，或需要附带不同排障字段时才定义子类，不按模块机械造空壳子类。
- **领域层零展示文案**：领域异常只存 `code` 与受控结构化字段，不拼接面向用户的自然语言句子。

```python
from enum import StrEnum


class ErrorCode(StrEnum):
    INVALID_REQUEST = "invalid_request"
    NOT_FOUND = "not_found"
    CONFLICT = "conflict"
    CONFIG_READ_FAILED = "config_read_failed"
    CONFIG_INVALID = "config_invalid"
    STORAGE_ERROR = "storage_error"
    UPSTREAM_ERROR = "upstream_error"
    TIMEOUT = "request_timeout"
    INTERNAL = "internal_error"


class AppError(Exception):
    """已知业务/领域错误的公共基类，只承载语义与受控事实。"""

    code: ErrorCode = ErrorCode.INTERNAL

    def __init__(
        self,
        detail: str = "",
        *,
        code: ErrorCode | None = None,
        params: dict[str, object] | None = None,
    ) -> None:
        if code is not None:
            self.code = code
        self.params: dict[str, object] = params or {}
        super().__init__(detail or str(self.code))


class NotFoundError(AppError):
    code = ErrorCode.NOT_FOUND


class StorageError(AppError):
    code = ErrorCode.STORAGE_ERROR


class ConfigLoadError(AppError):
    def __init__(
        self,
        *,
        file: str,
        code: ErrorCode,
        field: str | None = None,
    ) -> None:
        self.file = file
        self.field = field
        params: dict[str, object] = {"file": file}
        if field is not None:
            params["field"] = field
        super().__init__(f"config {file} ({code})", code=code, params=params)
```

---

## 3. 异常链与诊断上下文（Python 3.12 惯用法）

不同传播场景必须使用精确的 `raise` 语义，不得混用：

1. **跨语义边界翻译异常 → 必须 `raise DomainError(...) from exc`**：
   - 将驱动/底层库异常（如 `sqlite3.Error`、`httpx.HTTPError`、`OSError`）翻译为领域异常时，显式写 `from exc`，建立 `__cause__` 因果链；
   - 禁止直接 `raise DomainError(...)`（会被 Python 记作意外二次异常 `__context__`，误导排障）。
2. **同语义补充诊断上下文 → 使用 `exc.add_note(...)` + 裸 `raise`**：
   - 仅补充实体 ID、请求序号、文件路径等技术上下文且不改变错误分类时，使用 Python 3.11+ 原生 `exc.add_note(f"record_id={record_id}")` 后直接 `raise`，既保留原异常类型，又完整保留堆栈。
3. **局部清理后重抛原异常 → 必须裸 `raise`**：
   - 严禁写 `raise exc`（会覆写 traceback 起点，丢失深层调用栈）。
4. **审慎使用 `from None`**：
   - 仅在极少数公开 SDK 边界刻意屏蔽无意义内部解析异常时使用；服务端与内部编排层默认不用 `from None`，避免日志丢失根因。

```python
try:
    row = await repo.load_record(record_id)
except sqlite3.OperationalError as exc:
    raise StorageError(f"load record {record_id}") from exc
except AppError as exc:
    exc.add_note(f"record_id={record_id}")
    raise
```

---

## 4. 返回值与异常的边界、业务失败与代码 Bug

1. **可预期高频“查无此项”优先返回 `T | None`，不把异常当普通分支**：
   - 推荐命名自明：`find_*(...) -> T | None` 允许为空；`get_*(...) -> T` 或 `load_*(...) -> T` 在前提必须成立、缺失即无法继续时抛出 `NotFoundError`。
2. **区分业务异常与程序 Bug**：
   - `KeyError`、`TypeError`、`AttributeError`、`AssertionError` 等属于代码缺陷，不得在业务中间用宽泛 `except Exception:` 捕获并伪装成业务失败或入参无效；
   - 让未预期异常直达最外层边界记录完整 traceback，对外统一兜底为 `ErrorCode.INTERNAL`。

---

## 5. `try / except / else / finally`、资源释放与 `asyncio` 并发红线

1. **禁止裸 `except:`；收紧 `except Exception:` 的合法位置**：
   - 业务内部只捕获你能够明确处理或准确翻译的具体异常类型；
   - 宽泛 `except Exception:` **只允许出现在最外层边界**（HTTP 全局异常处理器、事件循环出口、Worker 消费外层、插件/任务隔离边界、CLI `main()` 入口）。
2. **最小化 `try` 块并用 `else` 隔离后续正常逻辑**：
   - 只把真正会抛目标异常的调用放进 `try`，成功后的处理放入 `else`，避免 `except` 意外吞掉后续无关代码的同类异常。
3. **严禁在 `finally` 中使用 `return` / `break` / `continue`**：
   - 这会静默吞掉 `try` 块中抛出的所有异常（含 `BaseException`）。资源释放优先使用 `with` / `async with`、`contextlib.ExitStack` / `AsyncExitStack`。
4. **`asyncio` 取消与超时规则**：
   - `asyncio.CancelledError` 继承自 `BaseException`。若在 `except asyncio.CancelledError:` 中执行状态回滚或资源清理，**清理完成后必须裸 `raise`**（除非当前就是顶层任务取消边界）；
   - 持久化/核心状态提交失败优先于取消，不得让取消吞掉已经发生的存储错误；
   - 异步超时统一优先使用 `async with asyncio.timeout(seconds):`（抛出标准 `TimeoutError`），并按来源区分局部子操作超时、上游依赖超时与总请求超时。
5. **并发多错与双错保留**：
   - `asyncio.TaskGroup` 等并发任务组失败会抛出 `ExceptionGroup`，按分类用 `except*` 处理，避免只取第一个子异常而丢掉其余故障；
   - 回滚或关闭资源本身失败时，记录诊断日志或附注到主异常，既不静默吞错，也不覆盖主异常分类。

---

## 6. 全出口统一白名单映射（Web / 异步流 / Worker / 回调 / CLI）

对外边界**不只是同步 HTTP 响应**。所有对外出口共享同一套白名单映射函数 `map_error(exc) -> WireError`：

1. **Web / API**：在全局异常处理器中映射 `AppError`、框架校验异常与未知 `Exception`；
2. **异步事件流与后台任务终态**：失败事件与落盘终态只写稳定 `code`（与受控 `params`），不写裸 `str(exc)`；
3. **插件/任务执行回执**：预期入参错误映射为受控反馈；内部 OS/网络/第三方异常只进日志，回执返回稳定错误码与安全说明；
4. **CLI / 脚本入口**：在 `main()` 捕获 `AppError` 向 `sys.stderr` 输出安全说明并返回明确非零退出码；捕获未知 `Exception` 记录完整 traceback 后仅向 `sys.stderr` 输出通用安全提示（`stdout` 保持干净，不混入错误堆栈）。

```python
from dataclasses import dataclass, field
from pydantic import ValidationError


@dataclass(frozen=True, slots=True)
class WireError:
    code: ErrorCode
    params: dict[str, object] = field(default_factory=dict)


def map_error(exc: Exception) -> WireError:
    if isinstance(exc, AppError):
        return WireError(code=exc.code, params=dict(exc.params))
    if isinstance(exc, ValidationError):
        # 仅保留受控字段路径与错误类型，显式剥离原始 input 与内部上下文，防回显敏感内容。
        fields = [
            {
                "path": ".".join(str(part) for part in item["loc"]),
                "type": item["type"],
            }
            for item in exc.errors(include_url=False, include_context=False, include_input=False)
        ]
        return WireError(code=ErrorCode.INVALID_REQUEST, params={"fields": fields})
    if isinstance(exc, TimeoutError):
        return WireError(code=ErrorCode.TIMEOUT)
    # 未命中白名单的一切异常统一安全兜底，永不读取 str(exc)。
    return WireError(code=ErrorCode.INTERNAL)
```

**严禁透传**：`str(exc)`、`repr(exc)`、`traceback.format_exc()`、未脱敏的校验 `input` 原文、上游原始响应体、SQL/OS 原始错误、配置原文或凭据。从磁盘/数据库回读的旧历史错误文本若无安全来源标记，展示边界一律按不可信处理并走安全兜底。

---

## 7. 日志与 Handle Errors Once

1. **只处理一次**：同一异常在某一层要么完整消化并记日志，要么补充 `add_note` / `raise ... from exc` 上抛，禁止每层都 `logger.exception` 再继续 `raise`。
2. **保留堆栈与链**：异常边界记录日志必须使用 `logger.exception("...")` 或 `logger.error("...", exc_info=exc)`，禁止 `logger.error(f"failed: {exc}")` 丢掉 traceback、`__cause__` 与 `__notes__`。
3. **收尾日志兜底**：当日志处理器已关闭或自身写入失败时，确保最终诊断能回退到 `sys.stderr`。

---

## 8. 编码与评审自检清单

- [ ] 自定义异常是否统一继承自单一应用根异常 `AppError(Exception)`，没有误继承 `BaseException` 或混入展示文案？
- [ ] 跨语义翻译是否使用 `raise ... from exc`，同语义补上下文是否使用 `exc.add_note(...)` + 裸 `raise`，没有写 `raise exc`？
- [ ] 业务内部是否已消除裸 `except:` 与宽泛 `except Exception:`，且 `asyncio.CancelledError` 清理后全部重新 `raise`？
- [ ] `finally` 块中是否存在会静默吞异常的 `return` / `break` / `continue`？
- [ ] 所有对外出口是否都走白名单映射，没有透传 `str(exc)`、`traceback`、第三方原始响应或未经脱敏的校验输入原文？
- [ ] 日志记录是否使用 `exc_info` / `logger.exception` 保留完整栈与异常链，且没有同一层既记日志又重抛？
