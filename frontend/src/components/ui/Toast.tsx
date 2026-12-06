import { useEffect, useEffectEvent } from 'react'
import { createPortal } from 'react-dom'
import { CircleCheck } from 'lucide-react'

export type ToastProps = {
    message: string
    onDismiss: () => void
    durationMs?: number
}

/** 轻量操作反馈提示条：经 useEffectEvent 稳定自动消失定时，挂载至 #root 内以接受 Overlay 的 inert 隔离。 */
export function Toast({ message, onDismiss, durationMs = 3000 }: ToastProps) {
    const dismiss = useEffectEvent(onDismiss)

    useEffect(() => {
        if (!message) return
        const timer = window.setTimeout(() => dismiss(), durationMs)
        return () => window.clearTimeout(timer)
    }, [message, durationMs])

    if (!message) return null
    const host = document.getElementById('root') ?? document.body

    return createPortal(
        <div className="toast-notice" role="status" aria-atomic="true">
            <CircleCheck size={18} strokeWidth={1.8} aria-hidden="true" />
            <span>{message}</span>
        </div>,
        host,
    )
}
