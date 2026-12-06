import { useId, type ReactNode } from 'react'
import { X } from 'lucide-react'
import { Overlay } from './Overlay'

export type ModalDialogProps = {
    category: string
    title: string
    closeLabel?: string
    size?: 'default' | 'compact'
    busy?: boolean
    error?: string
    describedBy?: string
    onClose: () => void
    children: ReactNode
}

/** 居中对话框形态壳：复用 Overlay 隔离原语，统一标题栏、关闭按钮、错误提示条与忙态防关闭。 */
export function ModalDialog({
    category,
    title,
    closeLabel,
    size = 'default',
    busy = false,
    error,
    describedBy,
    onClose,
    children,
}: ModalDialogProps) {
    const titleId = useId()
    const dialogClass = size === 'compact' ? 'modal-dialog modal-dialog-compact' : 'modal-dialog'

    return (
        <Overlay
            labelledBy={titleId}
            describedBy={describedBy}
            dismissible={!busy}
            onClose={onClose}
        >
            <section className={dialogClass}>
                <div className="dialog-heading">
                    <div>
                        <span className="section-label">{category}</span>
                        <h2 id={titleId}>{title}</h2>
                    </div>
                    <button
                        className="icon-button dialog-close"
                        type="button"
                        title="关闭"
                        aria-label={closeLabel ?? `关闭${title}对话框`}
                        onClick={onClose}
                        disabled={busy}
                    >
                        <X size={16} strokeWidth={1.8} aria-hidden="true" />
                    </button>
                </div>
                {error && (
                    <div className="dialog-error" role="alert">
                        <span>{error}</span>
                    </div>
                )}
                {children}
            </section>
        </Overlay>
    )
}

export type ConfirmDialogProps = {
    category: string
    title: string
    closeLabel?: string
    confirmLabel: string
    danger?: boolean
    busy?: boolean
    onConfirm: () => void
    onClose: () => void
    children: ReactNode
}

/** 二次确认对话框形态壳：基于 ModalDialog 统一说明文案关联与取消/确认操作栏。 */
export function ConfirmDialog({
    category,
    title,
    closeLabel,
    confirmLabel,
    danger = false,
    busy = false,
    onConfirm,
    onClose,
    children,
}: ConfirmDialogProps) {
    const bodyId = useId()
    const confirmClass = danger ? 'modal-primary modal-danger' : 'modal-primary'

    return (
        <ModalDialog
            category={category}
            title={title}
            closeLabel={closeLabel}
            size="compact"
            busy={busy}
            describedBy={bodyId}
            onClose={onClose}
        >
            <div className="modal-dialog-body" id={bodyId}>
                {children}
            </div>
            <div className="modal-actions">
                <button className="modal-secondary" type="button" onClick={onClose} disabled={busy}>
                    取消
                </button>
                <button
                    className={confirmClass}
                    type="button"
                    onClick={onConfirm}
                    disabled={busy}
                >
                    {confirmLabel}
                </button>
            </div>
        </ModalDialog>
    )
}

export type DrawerProps = {
    labelledBy: string
    onClose: () => void
    children: ReactNode
}

/** 左侧抽屉形态壳：复用 Overlay 隔离原语与嵌套栈，承载窄窗导航面板。 */
export function Drawer({ labelledBy, onClose, children }: DrawerProps) {
    return (
        <Overlay
            labelledBy={labelledBy}
            backdropClassName="drawer-backdrop"
            onClose={onClose}
        >
            <div className="drawer-pane">
                {children}
            </div>
        </Overlay>
    )
}
