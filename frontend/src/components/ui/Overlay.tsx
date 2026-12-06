import { useEffect, useEffectEvent, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'

export type OverlayProps = {
    labelledBy: string
    describedBy?: string
    dismissible?: boolean
    onClose: () => void
    backdropClassName?: string
    children: ReactNode
}

const openOverlays = new Set<HTMLElement>()
let previousBodyOverflow = ''
let previousRootAriaHidden: string | null = null
let previousRootInert = false

function lockBackground() {
    previousBodyOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'

    const root = document.getElementById('root')
    if (root) {
        previousRootAriaHidden = root.getAttribute('aria-hidden')
        previousRootInert = root.inert
        root.inert = true
        root.setAttribute('aria-hidden', 'true')
    }
}

function unlockBackground() {
    document.body.style.overflow = previousBodyOverflow

    const root = document.getElementById('root')
    if (root) {
        root.inert = previousRootInert
        if (previousRootAriaHidden === null) {
            root.removeAttribute('aria-hidden')
        } else {
            root.setAttribute('aria-hidden', previousRootAriaHidden)
        }
    }
}

function updateOverlayInteractivity() {
    const host = document.getElementById('overlay-root')
    const topElement = host?.lastElementChild ?? null
    for (const overlay of openOverlays) {
        overlay.inert = topElement !== overlay
    }
}

const FOCUSABLE_SELECTOR = [
    'button:not([disabled])',
    '[href]',
    'input:not([disabled]):not([type="hidden"])',
    'select:not([disabled])',
    'textarea:not([disabled])',
    '[tabindex]:not([tabindex="-1"])',
].join(',')

function getFocusableElements(container: HTMLElement | null): HTMLElement[] {
    if (!container) return []
    return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
        (element) => element.getClientRects().length > 0 && !element.closest('[inert]'),
    )
}

/** 仅限 components/ui 内部消费的模态隔离原语：挂载至 #overlay-root，管理嵌套栈、#root inert、焦点陷阱与恢复。 */
export function Overlay({
    labelledBy,
    describedBy,
    dismissible = true,
    onClose,
    backdropClassName = '',
    children,
}: OverlayProps) {
    const closeOnEscape = useEffectEvent(() => {
        if (dismissible) onClose()
    })
    const backdropRef = useRef<HTMLDivElement>(null)
    // 在子元素 autoFocus 执行前捕获原焦点，确保关闭后恢复到真实触发入口。
    const [previousActiveElement] = useState<HTMLElement | null>(() => (
        document.activeElement instanceof HTMLElement ? document.activeElement : null
    ))

    useEffect(() => {
        const backdrop = backdropRef.current
        if (!backdrop) return

        if (openOverlays.size === 0) {
            lockBackground()
        }
        openOverlays.add(backdrop)
        updateOverlayInteractivity()

        const isTopOverlay = () => backdrop.parentElement?.lastElementChild === backdrop

        const focusFirstElement = () => {
            const focusable = getFocusableElements(backdropRef.current)
            const first = focusable[0]
            if (first) {
                first.focus({ preventScroll: true })
            } else {
                backdropRef.current?.focus({ preventScroll: true })
            }
        }

        if (isTopOverlay() && !backdrop.contains(document.activeElement)) {
            focusFirstElement()
        }

        const handleKeyDown = (event: KeyboardEvent) => {
            if (!isTopOverlay() || event.defaultPrevented) return
            if (event.key === 'Escape') {
                event.preventDefault()
                event.stopPropagation()
                closeOnEscape()
                return
            }
            if (event.key !== 'Tab') return
            const focusable = getFocusableElements(backdropRef.current)
            if (focusable.length === 0) {
                event.preventDefault()
                backdropRef.current?.focus({ preventScroll: true })
                return
            }
            const first = focusable[0]
            const last = focusable[focusable.length - 1]
            if (!backdropRef.current?.contains(document.activeElement)) {
                event.preventDefault()
                first.focus({ preventScroll: true })
            } else if (event.shiftKey && document.activeElement === first) {
                event.preventDefault()
                last.focus({ preventScroll: true })
            } else if (!event.shiftKey && document.activeElement === last) {
                event.preventDefault()
                first.focus({ preventScroll: true })
            }
        }

        window.addEventListener('keydown', handleKeyDown)
        return () => {
            window.removeEventListener('keydown', handleKeyDown)
            openOverlays.delete(backdrop)
            updateOverlayInteractivity()

            if (openOverlays.size === 0) {
                unlockBackground()
                if (previousActiveElement?.isConnected) {
                    previousActiveElement.focus({ preventScroll: true })
                }
                return
            }

            const host = document.getElementById('overlay-root')
            const remainingTop = host?.lastElementChild instanceof HTMLElement ? host.lastElementChild : null
            if (remainingTop) {
                if (previousActiveElement?.isConnected && remainingTop.contains(previousActiveElement)) {
                    previousActiveElement.focus({ preventScroll: true })
                } else if (!remainingTop.contains(document.activeElement)) {
                    const fallback = getFocusableElements(remainingTop)[0]
                    ;(fallback ?? remainingTop).focus({ preventScroll: true })
                }
            }
        }
    }, [previousActiveElement])

    const host = document.getElementById('overlay-root')
    if (!host) {
        return null
    }

    const classes = backdropClassName ? `modal-backdrop ${backdropClassName}` : 'modal-backdrop'

    return createPortal(
        <div
            className={classes}
            ref={backdropRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            aria-labelledby={labelledBy}
            aria-describedby={describedBy}
            onMouseDown={(event) => {
                if (event.target === event.currentTarget && backdropRef.current?.parentElement?.lastElementChild === backdropRef.current) {
                    event.preventDefault()
                    if (dismissible) onClose()
                }
            }}
        >
            {children}
        </div>,
        host,
    )
}
