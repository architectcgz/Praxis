---
stage: architecture
scope: 存在共享交互资源、嵌套模态或复用形态的组件化 UI
triggers:
  - 实现 UI 弹窗、确认框、抽屉等模态浮层，或处理全局焦点陷阱与滚动锁
  - 组合跨业务特性模块、根布局或嵌套滚动容器
rule: 共享交互资源应有唯一管理者；视图形态和业务逻辑按实际复用与变化原因隔离。
---

# UI 模态浮层三层抽象与单向分层布局

## 根本错因

竞争全局单一资源（背景滚动锁、主应用交互隔离、嵌套打开栈、顶层关闭快捷键、焦点陷阱与关闭后焦点恢复）的底层机制，与按视觉模式复用的形态壳、独立演进的业务表单变化频率截然不同。把三者混在一起必然走向两个极端：要么各浮层各自锁滚动与监听全局快捷键，嵌套关闭时提前解锁背景或一次按键同时关闭多层；要么堆出靠 `variant` 与几十个互斥配置驱动的万能 Mega-Modal，牵一发动全身。同理，页面模块循环依赖或多层容器争夺滚动权会导致布局塌陷与滚动锚点失控。

## 适用边界

三层是存在多种复用形态时的职责划分，不要求每个弹窗新增三套组件。原生控件或组件库已经负责隔离、焦点与关闭时，先核实其保证，不能再叠一套管理器。单个订阅的建立与回收见[响应式生命周期](../logic/reactive-effect-lifecycle.md)。

## 审查要点

- **第一层（唯一无头行为原语）**：所有模态浮层统一挂载到独立于主应用根节点的专用浮层层，按全局打开栈计数对称管理背景滚动锁、主根节点 `inert`/交互隔离、嵌套顶层判定、快捷键/遮罩关闭与焦点恢复；严禁各浮层各自修改全局滚动状态、各自绑定全局关闭监听或靠布尔状态逐层透传隔离背景。
- **第二层（UI 形态薄壳）**：重复出现的对话框、二次确认框、侧滑抽屉等形态抽离为无业务逻辑的薄壳，仅通过内容插槽与少量视觉/无障碍参数暴露，严禁内置接口请求或业务判断。
- **第三层（独立业务控制器）**：各具体业务浮层独立维护自身表单状态、校验与领域副作用，通过组合嵌入对应形态壳，拒绝配置驱动的万能 Mega-Modal。
- **UI 模块单向分层与单一滚动职责**：应用入口编排业务域，业务域彼此不直接互调（跨领域流程由上层工作区/协调层编排），通用 UI 基础组件不承载业务规则；每个视觉区域仅保留唯一明确的滚动容器，内层内容页不篡改外层滚动契约。

## 正反例对照

### 例 1：全局隔离收口到唯一无头浮层原语，按打开栈对称加解锁

**[BAD] 抽屉与确认弹窗各自锁背景滚动、各自绑全局 Escape，嵌套关闭顶层时破坏底层状态**

```ts
function mountConfirmModal(onClose: () => void) {
    document.body.style.overflow = 'hidden'
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    window.addEventListener('keydown', onKey)
    return () => {
        document.body.style.overflow = '' // 底层抽屉仍未关闭，背景却已被提前解锁
        window.removeEventListener('keydown', onKey)
    }
}
```

**[GOOD] 所有浮层统一经唯一栈管理器：栈深度 0->1 加锁、1->0 解锁，仅最顶层响应关闭键**

```ts
const openStack: HTMLElement[] = []

function registerOverlay(el: HTMLElement, onEscape: () => void) {
    if (openStack.length === 0) lockAppRootAndScroll()
    openStack.push(el)
    syncInertForNonTop(openStack)

    const onKey = (e: KeyboardEvent) => {
        if (openStack[openStack.length - 1] !== el || e.defaultPrevented) return
        if (e.key === 'Escape') { e.preventDefault(); onEscape() }
    }
    window.addEventListener('keydown', onKey)

    return () => {
        window.removeEventListener('keydown', onKey)
        const idx = openStack.indexOf(el)
        if (idx >= 0) openStack.splice(idx, 1)
        syncInertForNonTop(openStack)
        if (openStack.length === 0) unlockAppRootAndScroll()
        restoreFocusToTopOrTrigger(openStack)
    }
}
```

### 例 2：薄形态壳 + 独立业务控制器组合复用，拒绝万能配置弹窗

**[BAD] 单一万能弹窗靠 `variant` 与膨胀互斥配置包办抽屉、确认框与多种业务表单**

```ts
type UniversalModalProps = {
    variant: 'drawer' | 'confirm' | 'create-form' | 'rename-form'
    danger?: boolean
    initialName?: string
    showPathPicker?: boolean
    onConfirm?: () => Promise<void>
    onSubmitRename?: (title: string) => Promise<void>
}
```

**[GOOD] 无业务形态薄壳封装统一外观与无障碍，独立业务控制器只管领域逻辑并组合装入**

```ts
// 第二层：无业务逻辑的 UI 形态薄壳（内部复用唯一无头 Overlay 原语）
type DialogShellProps = { title: string; busy: boolean; error?: string; onClose: () => void; body: ViewNode }

// 第三层：独立业务控制器只专注自身表单状态、校验与提交，通过组合装入 DialogShell
function RenameItemDialog(props: { initialTitle: string; busy: boolean; onSubmit: (title: string) => Promise<void>; onClose: () => void }) {
    // 独立持有 title 草稿与提交防重入，不污染公共 DialogShell
}
```
