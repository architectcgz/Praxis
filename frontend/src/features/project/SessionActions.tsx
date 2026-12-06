import { useEffect, useId, useLayoutEffect, useRef, useState, type SubmitEvent } from 'react'
import { Ellipsis, FolderOpen, Pencil, Trash2 } from 'lucide-react'
import { ConfirmDialog, ModalDialog } from '../../components/ui'
import { sessionMenuPlacement } from './sessionMenuPlacement'

export type SessionActionsProps = {
    title: string
    busy: boolean
    disabled: boolean
    onDelete: () => Promise<boolean>
    onRename: (expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealFile: () => Promise<boolean>
    onModalOpenChange?: (open: boolean) => void
}

/** 会话项操作菜单：提供带 expectedTitle 的条件重命名、定位主日志与二次确认删除。 */
export function SessionActions({
    title,
    busy,
    disabled,
    onDelete,
    onRename,
    onRevealFile,
    onModalOpenChange,
}: SessionActionsProps) {
    const menuID = useId()
    const [open, setOpen] = useState(false)
    const [dialog, setDialog] = useState<'delete' | 'rename' | null>(null)
    const menuRef = useRef<HTMLDivElement>(null)
    const triggerRef = useRef<HTMLButtonElement>(null)

    useEffect(() => {
        if (!onModalOpenChange) return
        const isOpen = dialog !== null
        onModalOpenChange(isOpen)
        return () => {
            if (isOpen) onModalOpenChange(false)
        }
    }, [dialog, onModalOpenChange])

    useLayoutEffect(() => {
        const menu = menuRef.current
        const anchor = menu?.parentElement
        const scroll = anchor?.closest<HTMLElement>('.scroll-region')
        const trigger = triggerRef.current
        if (!open || !menu || !anchor || !scroll || !trigger) return

        const closeMenu = (restoreFocus = false) => {
            if (restoreFocus) trigger.focus({ preventScroll: true })
            setOpen(false)
        }
        if (disabled) {
            closeMenu()
            return
        }

        const updatePlacement = () => {
            const rect = scroll.getBoundingClientRect()
            const top = Math.max(0, rect.top + scroll.clientTop)
            const bottom = Math.min(window.innerHeight, rect.top + scroll.clientTop + scroll.clientHeight)
            const placement = sessionMenuPlacement(
                anchor.getBoundingClientRect(),
                { top, bottom },
                menu.scrollHeight + menu.offsetHeight - menu.clientHeight,
            )
            if (scroll.clientWidth === 0 || !placement) {
                closeMenu()
                return
            }
            menu.dataset.placement = placement.placement
            menu.style.maxHeight = `${placement.maxHeight}px`
            menu.style.visibility = 'visible'
        }

        updatePlacement()
        menu.querySelector<HTMLButtonElement>('button')?.focus({ preventScroll: true })

        const closeOnOutsidePress = (event: PointerEvent) => {
            if (event.target instanceof Node && !anchor.contains(event.target)) closeMenu()
        }
        const closeOnScroll = () => closeMenu(menu.contains(document.activeElement))
        const onKeyDown = (event: KeyboardEvent) => {
            if (!anchor.contains(document.activeElement)) return
            if (event.key === 'Escape' || event.key === 'Tab') {
                if (event.key === 'Escape') {
                    event.preventDefault()
                    event.stopPropagation()
                }
                closeMenu(true)
                return
            }
            const items = Array.from(menu.querySelectorAll<HTMLButtonElement>('[role="menuitem"]'))
            const index = items.indexOf(document.activeElement as HTMLButtonElement)
            let next = -1
            switch (event.key) {
                case 'ArrowDown': next = (index + 1) % items.length; break
                case 'ArrowUp': next = (index - 1 + items.length) % items.length; break
                case 'Home': next = 0; break
                case 'End': next = items.length - 1; break
            }
            if (next >= 0) {
                event.preventDefault()
                items[next].focus()
            }
        }

        const observer = new ResizeObserver(updatePlacement)
        observer.observe(scroll)
        scroll.addEventListener('scroll', closeOnScroll)
        window.addEventListener('resize', updatePlacement)
        document.addEventListener('pointerdown', closeOnOutsidePress, true)
        document.addEventListener('keydown', onKeyDown)
        return () => {
            observer.disconnect()
            scroll.removeEventListener('scroll', closeOnScroll)
            window.removeEventListener('resize', updatePlacement)
            document.removeEventListener('pointerdown', closeOnOutsidePress, true)
            document.removeEventListener('keydown', onKeyDown)
        }
    }, [open, disabled])

    const closeMenu = () => {
        triggerRef.current?.focus({ preventScroll: true })
        setOpen(false)
    }

    return (
        <>
            <div
                className="session-row-actions"
                onBlur={(event) => {
                    if (!event.currentTarget.contains(event.relatedTarget)) setOpen(false)
                }}
            >
                <button
                    ref={triggerRef}
                    className="icon-button session-menu-trigger"
                    type="button"
                    title="会话操作"
                    aria-label={`打开会话 ${title || '未命名会话'} 操作`}
                    aria-haspopup="menu"
                    aria-expanded={open}
                    aria-controls={open ? menuID : undefined}
                    onClick={() => setOpen((current) => !current)}
                    onKeyDown={(event) => {
                        if (event.key === 'ArrowDown') {
                            event.preventDefault()
                            event.stopPropagation()
                            setOpen(true)
                            if (open) menuRef.current?.querySelector<HTMLButtonElement>('button')?.focus()
                        }
                    }}
                    disabled={disabled}
                >
                    <Ellipsis size={15} strokeWidth={1.8} aria-hidden="true" />
                </button>
                {open && (
                    <div className="session-actions-menu" role="menu" aria-label="会话操作" id={menuID} ref={menuRef}>
                        <button
                            type="button"
                            role="menuitem"
                            tabIndex={-1}
                            className="session-action"
                            onClick={() => { closeMenu(); setDialog('rename') }}
                        >
                            <Pencil size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>重命名会话</span>
                        </button>
                        <button
                            type="button"
                            role="menuitem"
                            tabIndex={-1}
                            className="session-action"
                            onClick={() => { closeMenu(); void onRevealFile() }}
                        >
                            <FolderOpen size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>定位主日志文件</span>
                        </button>
                        <button
                            type="button"
                            role="menuitem"
                            tabIndex={-1}
                            className="session-action-danger"
                            onClick={() => { closeMenu(); setDialog('delete') }}
                        >
                            <Trash2 size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>删除会话</span>
                        </button>
                    </div>
                )}
            </div>

            {dialog === 'delete' && (
                <ConfirmDialog
                    category="会话操作"
                    title="删除会话"
                    closeLabel="关闭删除会话对话框"
                    confirmLabel={busy ? '删除中…' : '彻底删除'}
                    danger
                    busy={busy}
                    onClose={() => setDialog(null)}
                    onConfirm={() => {
                        void onDelete().then((ok) => {
                            if (ok) setDialog(null)
                        })
                    }}
                >
                    <p>
                        确定彻底删除会话“{title || '未命名会话'}”吗？正在执行的任务会被立即停止，所有对话与子代理历史均会被永久删除且不可恢复。
                    </p>
                </ConfirmDialog>
            )}
            {dialog === 'rename' && (
                <RenameSessionDialog
                    initialTitle={title}
                    busy={busy}
                    onClose={() => setDialog(null)}
                    onSubmit={async (nextTitle) => {
                        if (await onRename(title, nextTitle)) setDialog(null)
                    }}
                />
            )}
        </>
    )
}

function RenameSessionDialog({
    initialTitle,
    busy,
    onClose,
    onSubmit,
}: {
    initialTitle: string
    busy: boolean
    onClose: () => void
    onSubmit: (title: string) => Promise<void>
}) {
    const [title, setTitle] = useState(initialTitle)
    const inputID = useId()
    const normalizedTitle = title.trim()

    const submit = (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        if (!busy && normalizedTitle) void onSubmit(normalizedTitle)
    }

    return (
        <ModalDialog
            category="会话操作"
            title="重命名会话"
            closeLabel="关闭重命名会话对话框"
            size="compact"
            busy={busy}
            onClose={onClose}
        >
            <form className="project-form" onSubmit={submit}>
                <label htmlFor={inputID}>会话名称</label>
                <input
                    id={inputID}
                    value={title}
                    onChange={(event) => setTitle(event.target.value)}
                    autoComplete="off"
                    autoFocus
                    required
                    disabled={busy}
                />
                <div className="modal-actions">
                    <button className="modal-secondary" type="button" onClick={onClose} disabled={busy}>取消</button>
                    <button className="modal-primary" type="submit" disabled={busy || !normalizedTitle}>
                        {busy ? '保存中…' : '保存'}
                    </button>
                </div>
            </form>
        </ModalDialog>
    )
}
