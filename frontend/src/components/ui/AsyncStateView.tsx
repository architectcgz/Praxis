import type { ReactNode } from 'react'
import { CircleAlert, LoaderCircle, RefreshCw } from 'lucide-react'
import type { AppError } from '../../api'

export type AsyncViewState =
    | { status: 'ready' }
    | {
        status: 'loading'
        label?: string
    }
    | {
        status: 'error'
        error: AppError
        title?: string
        onRetry?: () => void
        retryLabel?: string
    }
    | {
        status: 'empty'
        content?: ReactNode
    }

export type AsyncViewStatus = AsyncViewState['status']

export type AsyncStateViewProps = {
    state: AsyncViewState
    compact?: boolean
    children?: ReactNode
}

/**
 * 统一区分“加载中 / 真实为空 / 加载失败+就地重试 / 已就绪”四态：
 * 严禁在加载失败时退化为空数据占位，非破坏性刷新期间由调用方保持 status='ready' 以保留既有内容与草稿。
 */
export function AsyncStateView({
    state,
    compact = false,
    children,
}: AsyncStateViewProps) {
    if (state.status === 'ready') {
        return <>{children}</>
    }

    if (state.status === 'loading') {
        return (
            <div className={`async-state async-state-loading${compact ? ' is-compact' : ''}`} role="status" aria-busy="true">
                <LoaderCircle size={compact ? 15 : 18} className="is-spinning" aria-hidden="true" />
                <span>{state.label ?? '正在加载'}</span>
            </div>
        )
    }

    if (state.status === 'error') {
        return (
            <div className={`async-state async-state-error${compact ? ' is-compact' : ''}`} role="alert">
                <div className="async-state-error-head">
                    <CircleAlert size={compact ? 15 : 18} strokeWidth={1.8} aria-hidden="true" />
                    <strong>{state.title ?? '加载失败'}</strong>
                </div>
                <p className="async-state-error-message">{state.error.message}</p>
                {state.onRetry && (
                    <button className="quiet-button async-state-retry" type="button" onClick={state.onRetry}>
                        <RefreshCw size={13} strokeWidth={1.9} aria-hidden="true" />
                        <span>{state.retryLabel ?? '重试加载'}</span>
                    </button>
                )}
            </div>
        )
    }

    return (
        <div className={`async-state async-state-empty${compact ? ' is-compact' : ''}`}>
            {state.content}
        </div>
    )
}
