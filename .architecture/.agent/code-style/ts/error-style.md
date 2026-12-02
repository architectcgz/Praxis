# TypeScript 错误处理规范

本文约定 TypeScript 项目的通用错误处理准则，消除边界类型断言、错误码漂移、文本猜测分支与异步错误反馈串台。与后端配合采用 **`{ code, params? }` 契约**：后端只传稳定错误码与受控结构化参数，展示文案统一由前端渲染。

---

## 1. 边界一次归一化，内部只消费强类型错误

JavaScript / TypeScript 的 `catch (err: unknown)` 不保证抛出值的类型。禁止将原始 `unknown` 异常直接存进状态或在组件渲染期反复解析。

- **唯一规范化结构**：在最外层 I/O、RPC 或宿主桥接调用边界，将所有可预期失败立即转换为统一的 `AppError`：

```ts
export type ErrorParams = Readonly<Record<string, unknown>>

export interface AppError {
    readonly code: ApiErrorCode | 'unknown'
    readonly message: string // 由前端在边界按 code + params 渲染出的安全展示文案
    readonly params?: ErrorParams
    readonly rawCode?: string // 后端新增但前端尚未认识的未知码，仅用于诊断
}
```

- **本地故障与远端错误同构**：前端本地前置失败（如网络离线、运行环境不可用）也直接构造同一 `AppError` 并携带稳定 `code`，不维护“远端一套信封、本地一套裸 Error”的割裂表示。
- **渲染层零解析**：异步操作在 `catch` 处归一化一次并写入状态；展示组件只读取 `error.message` 与 `error.code`，不在 render 中重复调用错误解析函数。

---

## 2. 精确解包传输信封，禁止猜测任意异常文本

- **只在明确的远程/桥接出口解包**：传输信封 `{"code": "...", "params": {...}}` 只在调用后端接口的统一包装入口处做精确解析与字段类型校验（校验 `code` 为非空字符串，`params` 若存在必须为普通对象）。
- **禁止从任意异常中搜索 `{...}` 截串**：不要在通用错误处理工具里对任意 `Error.message` 截取首尾花括号来猜测信封，避免把运行时异常、DOM 或浏览器 API 异常误当成后端协议信封。
- **未知码与异常参数安全降级**：若合法传输信封携带的 `code` 不在前端已知集合中，将 `code` 归为 `'unknown'` 并记入 `rawCode`，展示通用安全兜底文案；参数缺失或字段类型不符合预期时，安全退回该 `code` 的基础兜底文案，不抛异常也不渲染 `undefined`。

---

## 3. 编译期穷尽码表覆盖全部结构化错误码

跨端传递的稳定错误码往往不止同步接口一组，还可能包含异步事件终态码或后台任务状态码。

- **用 `Record<Code, Formatter>` 替代手写 `switch`**：每一组错误码必须建立独立的编译期穷尽渲染/兜底表，确保新增错误码时若漏配对应条目，TypeScript 编译直接报错。

```ts
export const API_ERROR_CODES = {
    invalidRequest: 'invalid_request',
    configInvalid: 'config_invalid',
    serviceUnavailable: 'service_unavailable',
    requestTimeout: 'request_timeout',
    notFound: 'not_found',
    internal: 'internal_error',
} as const

export type ApiErrorCode = (typeof API_ERROR_CODES)[keyof typeof API_ERROR_CODES]

type ErrorMessageEntry = string | ((params?: ErrorParams) => string)

const API_ERROR_MESSAGES: Record<ApiErrorCode, ErrorMessageEntry> = {
    [API_ERROR_CODES.invalidRequest]: (params) => {
        const field = typeof params?.field === 'string' ? params.field : ''
        return field ? `字段 ${field} 格式无效。` : '请求格式无效。'
    },
    [API_ERROR_CODES.configInvalid]: (params) => {
        const file = typeof params?.file === 'string' ? params.file : ''
        const field = typeof params?.field === 'string' ? params.field : ''
        if (file && field) return `配置文件 ${file} 的 ${field} 字段无效。`
        if (file) return `配置文件 ${file} 内容无效。`
        return '配置内容无效，请检查配置文件格式与字段。'
    },
    [API_ERROR_CODES.serviceUnavailable]: '服务当前不可用，请稍后重试。',
    [API_ERROR_CODES.requestTimeout]: '请求超时，请稍后重试。',
    [API_ERROR_CODES.notFound]: '找不到请求的资源。',
    [API_ERROR_CODES.internal]: '内部错误，无法完成操作。',
}

const DEFAULT_ERROR_MESSAGE = '操作未完成。'

export function isApiErrorCode(value: string): value is ApiErrorCode {
    return Object.hasOwn(API_ERROR_MESSAGES, value)
}

export function formatApiErrorMessage(code: string, params?: ErrorParams): string {
    if (!isApiErrorCode(code)) return DEFAULT_ERROR_MESSAGE
    const entry = API_ERROR_MESSAGES[code]
    return typeof entry === 'function' ? entry(params) : entry
}
```

- **禁止裸码直接上屏**：任何接口失败、异步终态失败或历史回读失败，都不得把原始枚举码字符串直接展示给终端用户。
- **同步维护**：新增或删除跨端稳定错误码时，必须同步更新对应码定义与 `Record` 映射表，不为单条文案随意增码。

---

## 4. 程序分支只认错误码，严禁解析文案或正文

- **展示规则**：统一在边界按 `code + params` 渲染展示文案，缺省或未知参数安全回落到该 `code` 的基础兜底文案。
- **分支规则**：一切程序行为判断（如引导跳转、决定是否重试、区分超时与主动取消）**只能依赖 `error.code` 或后端显式返回的结构化状态字段**。
- **严禁文案反推**：禁止用正则或子串匹配扫描错误文案、提示前缀或非结构化正文来推断状态分类；缺少结构化分类的旧数据如实展示通用失败态，正文仅作展示。

---

## 5. 异步反馈归属与错误边界职责

1. **错误反馈必须携带目标归属**：异步操作产生的错误与提示应绑定操作目标及请求代次（例如 `{ targetId, generation, error }`），视图只渲染属于当前目标的反馈。
   - 禁止依赖被动 `useEffect` 在切换目标时手动清空旧错误（易造成切换瞬间闪旧错或竞态）；
   - 新操作的反馈不得被旧操作遗留的错误横幅长期遮挡。
2. **显式区分“加载失败”与“已加载但为空”**：请求失败必须保留明确的失败态与重试入口，禁止在失败后把数据置为 `[]` 并误显示空状态。
3. **区分可预期业务失败与未预期渲染崩溃**：
   - 可预期业务失败通过 `AppError` 在对应交互区域精准提示并允许恢复；
   - `ErrorBoundary` 只兜底未预期渲染异常，提供通用失败说明与恢复入口，**不得**将任意渲染异常臆断为特定业务故障。
4. **不在事件回调中静默吞错或裸抛未处理异常**：入站事件解码失败时必须显式降级或记录清晰诊断，不能只抛异常导致界面停留在永不结束的等待态。

---

## 6. 编码与评审自检清单

- [ ] I/O 与接口调用边界是否已完成一次精确解包并按 `{ code, params? }` 统一归一化为 `AppError`，且没有从任意异常文本中猜测协议信封？
- [ ] 所有跨端约定的结构化错误码集合是否都使用 `Record<Code, ...>` 做编译期穷尽渲染/兜底，没有裸码直接展示给用户？
- [ ] 参数渲染是否在字段缺失或类型不符时安全回落基础文案，没有把 `undefined` 或未校验原始对象直接拼入提示？
- [ ] 全仓是否存在通过匹配错误文案或非结构化文本来决定程序分支的代码？
- [ ] 异步操作的错误反馈是否绑定了目标归属与代次，且显式区分了“加载失败”与“已加载但为空”？
- [ ] `ErrorBoundary` 是否只承担通用渲染崩溃兜底，没有臆断具体业务原因？
