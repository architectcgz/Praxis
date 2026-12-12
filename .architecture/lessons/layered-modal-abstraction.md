---
archived: true
archived_to: [code-guardrails]
---

# 模态浮层分层抽象：无头隔离原语、样式形态壳与独立业务控制

## 核心思考方式

设计弹窗、二次确认框、侧滑抽屉等模态浮层时，常见两个极端：要么每个弹窗各写一套遮罩与按键监听，导致嵌套叠加时互相打架；要么试图造一个包含几十个配置项的“万能 Modal 组件”，把样式和业务逻辑全揉进同一个巨型组件里。

根因在于没有把**复用边界和变化频率截然不同的三类职责**正交拆开：

1. **全局行为原语（必须全局唯一、严格共享）**：Portal 挂载、背景滚动锁、主应用根节点 `inert` 隔离、多层嵌套栈、焦点陷阱与关闭后焦点恢复、顶层 `Escape` 与遮罩关闭。凡是竞争全局单一资源（`body`、主根节点、顶层按键事件）的机制，必须收口在唯一底层原语中协调。
2. **UI 形态壳（按视觉模式复用的薄容器）**：居中对话框（标题栏、关闭按钮、错误区、操作栏）、二次确认框、侧滑抽屉等。它们复用底层原语，只负责统一 DOM 骨架、无障碍关联与样式变体，不包含业务状态。
3. **业务控制逻辑（按业务域独立演进）**：表单输入与校验、原生选择器联动、异步提交与加载态防关闭、确认后的领域副作用。应通过组合方式注入 UI 形态壳，而不是收拢到公共组件的配置分支里。

## 落地拆分 / 判断标准

1. **第一层：无头行为原语（Overlay Primitive）**
   - 将所有模态浮层统一挂载到独立于主应用根节点（如 `#root`）的专用挂载点（如 `#overlay-root`），并在模块级维护单一打开栈（如 `openOverlays`）。
   - 严格按栈计数对称加解锁：仅在栈深度由 0 变 1 时锁定 `body` 滚动并将主应用根节点置为 `inert` 与 `aria-hidden="true"`；仅在最后一层卸载（由 1 变 0）时还原现场，避免把 `isModalOpen` 布尔值层层透传到每个业务子组件。
   - 多层嵌套时，仅最顶层浮层可交互、捕获 `Tab`/`Shift+Tab` 焦点循环并响应 `Escape` 与遮罩点击；底层浮层自动置为 `inert`，顶层关闭后焦点回落到下层浮层或原触发元素。
   - 原语层只暴露机制级接口（如 `labelledBy`、`onClose`、`dismissible`、`backdropClassName`），不假设标题、按钮或表单布局。
2. **第二层：UI 形态壳（Styled Shell）**
   - 当同类视觉形态（如标准表单对话框、危险二次确认框、侧滑抽屉）在多个业务中重复出现时，在原语之上抽离薄样式壳，统一处理标题区、关闭按钮、错误横幅、底部按钮栏及 `aria-labelledby`/`aria-describedby` 绑定。
   - 样式壳仅通过 `children` 插槽与少量视觉/交互参数（如 `tone="danger"`、`busy`、`title`）对外暴露，严禁在样式壳内直接请求接口或写业务判断。
3. **第三层：业务控制层（Feature Controller）**
   - 每个具体业务浮层作为独立组件或独立 Hook 维护自身状态机、输入校验、接口调用与成功后收尾逻辑，再把内容组合进合适的 UI 形态壳。
   - 同一套底层原语配合不同样式壳与不同业务控制器，实现“机制统一、视觉解耦、逻辑隔离”。

## 常见反模式

- **各弹窗各自管理全局隔离**：每个浮层独立修改 `body.style.overflow` 并向 `window` 注册 `Escape` 监听，在“抽屉内打开确认框”等嵌套场景下，关闭顶层会提前解锁背景，按一次 `Escape` 会同时关掉多层浮层。
- **只抽底层原语却裸写重复外壳**：所有业务浮层都直接手写底层 `Overlay` 内部结构，导致标题区、关闭按钮、错误提示条、按钮栏与 `if (!busy) onClose()` 在每个业务组件里重复复制。
- **配置驱动的万能 Mega-Modal**：用单一组件接收 `type: 'drawer' | 'confirm' | 'form'` 与大量互斥可选 props，内部堆砌条件分支；每增加一种特殊表单或异步交互都必须修改公共组件并扩大回归面。
- **靠布尔透传手工隔离背景**：把 `modalOpen` 从顶层一路传给侧栏、顶栏和提示条分别设 `inert`，一旦新增页面区域就会漏传，导致键盘焦点逃逸到遮罩背后的常驻界面。

## 正反案例对照

### 案例 1：底层隔离与嵌套栈收口到唯一原语，避免多浮层互相破坏全局状态

**[BAD] 抽屉与确认弹窗各自锁滚动、各自监听 Escape，嵌套时互相打架**

```tsx
function Drawer({ onClose, children }: DrawerProps) {
    useEffect(() => {
        document.body.style.overflow = 'hidden'
        const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
        window.addEventListener('keydown', onKey)
        return () => {
            document.body.style.overflow = ''
            window.removeEventListener('keydown', onKey)
        }
    }, [onClose])
    return <div className="drawer-backdrop">{children}</div>
}

function ConfirmModal({ onClose, children }: ConfirmProps) {
    useEffect(() => {
        document.body.style.overflow = 'hidden'
        const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
        window.addEventListener('keydown', onKey)
        return () => {
            // 确认框关闭时直接清空 overflow，此时底层 Drawer 仍未关闭，背景已可滚动
            // 且按一次 Escape 会同时触发 Drawer 与 ConfirmModal 两个监听
            document.body.style.overflow = ''
            window.removeEventListener('keydown', onKey)
        }
    }, [onClose])
    return <div className="modal-backdrop">{children}</div>
}
```

**[GOOD] 所有浮层统一走唯一 Overlay 原语，按全局栈计数协调隔离与顶层交互**

```tsx
const openOverlays = new Set<HTMLElement>()

function Overlay({ labelledBy, onClose, dismissible = true, backdropClassName = '', children }: OverlayProps) {
    const backdropRef = useRef<HTMLDivElement>(null)
    const handleEscape = useEffectEvent(() => {
        if (dismissible) onClose()
    })

    useEffect(() => {
        const backdrop = backdropRef.current
        if (!backdrop) return

        if (openOverlays.size === 0) lockRootAndScroll()
        openOverlays.add(backdrop)
        syncInertForNonTopOverlays(openOverlays)

        const isTop = () => backdrop.parentElement?.lastElementChild === backdrop
        const handleKeyDown = (event: KeyboardEvent) => {
            if (!isTop() || event.defaultPrevented) return
            if (event.key === 'Escape') {
                event.preventDefault()
                handleEscape()
            }
            // 同处统一维护 Tab / Shift+Tab 焦点陷阱
        }

        window.addEventListener('keydown', handleKeyDown)
        return () => {
            window.removeEventListener('keydown', handleKeyDown)
            openOverlays.delete(backdrop)
            syncInertForNonTopOverlays(openOverlays)
            if (openOverlays.size === 0) unlockRootAndScroll()
            restoreFocusToRemainingTopOrTrigger()
        }
    }, [])

    return createPortal(
        <div
            ref={backdropRef}
            className={backdropClassName ? `modal-backdrop ${backdropClassName}` : 'modal-backdrop'}
            role="dialog"
            aria-modal="true"
            aria-labelledby={labelledBy}
        >
            {children}
        </div>,
        document.getElementById('overlay-root')!,
    )
}
```

### 案例 2：通过“薄样式壳 + 独立业务控制”组合复用，拒绝万能配置弹窗

**[BAD] 一个万能 Modal 用模式枚举与膨胀 props 同时包办样式和业务流程**

```tsx
type UniversalModalProps = {
    variant: 'drawer' | 'confirm' | 'project-form' | 'rename-form'
    title?: string
    message?: string
    danger?: boolean
    initialName?: string
    showPathPicker?: boolean
    onConfirm?: () => Promise<void>
    onSubmitProject?: (name: string, path: string) => Promise<void>
    onSubmitRename?: (title: string) => Promise<void>
    onClose: () => void
    children?: ReactNode
}

// 样式、表单状态、异步校验和抽屉逻辑全挤在同一个大组件里
function UniversalModal(props: UniversalModalProps) {
    if (props.variant === 'drawer') { /* ... */ }
    if (props.variant === 'confirm') { /* ... */ }
    if (props.variant === 'project-form') { /* 内部掺杂目录选择与表单校验 */ }
    if (props.variant === 'rename-form') { /* 另一套表单逻辑 */ }
    return null
}
```

**[GOOD] 在 Overlay 上按视觉形态拆薄壳，各业务组件独立持有控制逻辑并组合装入**

```tsx
// 第二层：无业务逻辑的 UI 形态壳（共享 Overlay 隔离能力）
function Drawer({ labelledBy, onClose, children }: DrawerProps) {
    return (
        <Overlay labelledBy={labelledBy} backdropClassName="drawer-backdrop" onClose={onClose}>
            <div className="drawer-pane">{children}</div>
        </Overlay>
    )
}

function ModalDialog({ category, title, busy, error, onClose, children }: ModalDialogProps) {
    const titleId = useId()
    return (
        <Overlay labelledBy={titleId} dismissible={!busy} onClose={onClose}>
            <section className="dialog-card">
                <header className="dialog-heading">
                    <div>
                        <span className="section-label">{category}</span>
                        <h2 id={titleId}>{title}</h2>
                    </div>
                    <button type="button" onClick={onClose} disabled={busy} aria-label="关闭">X</button>
                </header>
                {error && <div className="dialog-error" role="alert">{error}</div>}
                {children}
            </section>
        </Overlay>
    )
}

function ConfirmDialog({ title, message, confirmLabel, danger, busy, onConfirm, onClose }: ConfirmDialogProps) {
    return (
        <ModalDialog category="操作确认" title={title} busy={busy} onClose={onClose}>
            <p className="dialog-message">{message}</p>
            <div className="modal-actions">
                <button type="button" onClick={onClose} disabled={busy}>取消</button>
                <button
                    type="button"
                    className={danger ? 'modal-primary modal-danger' : 'modal-primary'}
                    onClick={() => void onConfirm()}
                    disabled={busy}
                >
                    {confirmLabel}
                </button>
            </div>
        </ModalDialog>
    )
}

// 第三层：独立业务控制器只专注领域状态、校验与接口，通过组合嵌入对应外壳
function RenameItemDialog({ initialTitle, busy, onSubmit, onClose }: RenameItemDialogProps) {
    const [title, setTitle] = useState(initialTitle)
    const normalized = title.trim()

    return (
        <ModalDialog category="条目管理" title="重命名" busy={busy} onClose={onClose}>
            <form onSubmit={(e) => { e.preventDefault(); if (normalized && !busy) void onSubmit(normalized) }}>
                <input value={title} onChange={(e) => setTitle(e.target.value)} autoFocus disabled={busy} />
                <div className="modal-actions">
                    <button type="button" onClick={onClose} disabled={busy}>取消</button>
                    <button type="submit" disabled={busy || !normalized}>保存</button>
                </div>
            </form>
        </ModalDialog>
    )
}
```
