import { Component, type ErrorInfo, type ReactNode } from 'react'
import { AlertTriangle, RefreshCw, RotateCcw } from 'lucide-react'

export type ErrorBoundaryFallbackProps = {
    error: Error
    reset: () => void
}

export type ErrorBoundaryProps = {
    children: ReactNode
    fallback: ReactNode | ((props: ErrorBoundaryFallbackProps) => ReactNode)
    resetKeys?: readonly unknown[]
    onError?: (error: Error, info: ErrorInfo) => void
    onReset?: () => void
}

type ErrorBoundaryState = {
    error: Error | null
}

function areResetKeysChanged(prev?: readonly unknown[], next?: readonly unknown[]): boolean {
    if (prev === next) return false
    if (!prev || !next || prev.length !== next.length) return true
    for (let index = 0; index < prev.length; index += 1) {
        if (!Object.is(prev[index], next[index])) {
            return true
        }
    }
    return false
}

function normalizeError(error: unknown): Error {
    return error instanceof Error ? error : new Error(String(error))
}

/**
 * 通用无业务渲染错误边界原语：
 * 仅负责捕获子树同步渲染异常、按 resetKeys 自动复位与显式 reset 恢复，不包含业务文案与样式。
 */
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
    state: ErrorBoundaryState = { error: null }

    static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
        return { error: normalizeError(error) }
    }

    componentDidCatch(error: Error, info: ErrorInfo) {
        if (this.props.onError) {
            this.props.onError(error, info)
            return
        }
        console.error('组件渲染失败。', error, info)
    }

    componentDidUpdate(prevProps: ErrorBoundaryProps) {
        if (this.state.error !== null && areResetKeysChanged(prevProps.resetKeys, this.props.resetKeys)) {
            this.setState({ error: null })
        }
    }

    reset = () => {
        this.props.onReset?.()
        this.setState({ error: null })
    }

    render() {
        const { error } = this.state
        if (!error) {
            return this.props.children
        }
        const { fallback } = this.props
        if (typeof fallback === 'function') {
            return fallback({ error, reset: this.reset })
        }
        return fallback
    }
}

export type RenderFallbackProps = {
    title: string
    description: string
    compact?: boolean
    onRetry: () => void
    retryLabel?: string
    onReload?: (() => void) | null
    reloadLabel?: string
    extraActions?: ReactNode
}

function reloadCurrentPage() {
    window.location.reload()
}

/**
 * 局部渲染异常降级视图：
 * 用于隔离单个会话页签、子代理面板或单条对话输出的渲染崩溃，提供局部“重试”与“刷新页面”兜底。
 */
export function RenderFallback({
    title,
    description,
    compact = false,
    onRetry,
    retryLabel = '重试',
    onReload = reloadCurrentPage,
    reloadLabel = '刷新页面',
    extraActions,
}: RenderFallbackProps) {
    return (
        <div className={`render-fallback${compact ? ' is-compact' : ''}`} role="alert">
            <div className="render-fallback-card">
                <div className="render-fallback-head">
                    <AlertTriangle size={compact ? 15 : 18} strokeWidth={1.85} aria-hidden="true" />
                    <strong>{title}</strong>
                </div>
                <p className="render-fallback-description">{description}</p>
                <div className="render-fallback-actions">
                    <button className="quiet-button" type="button" onClick={onRetry}>
                        <RotateCcw size={13} strokeWidth={1.9} aria-hidden="true" />
                        <span>{retryLabel}</span>
                    </button>
                    {extraActions}
                    {onReload && (
                        <button className="quiet-button render-fallback-reload" type="button" onClick={onReload}>
                            <RefreshCw size={13} strokeWidth={1.9} aria-hidden="true" />
                            <span>{reloadLabel}</span>
                        </button>
                    )}
                </div>
            </div>
        </div>
    )
}
