import type { ErrorInfo, ReactNode } from 'react'
import { RefreshCw, TriangleAlert } from 'lucide-react'
import { ErrorBoundary } from '../components/ui'
import './error-boundary.css'

export type WorkspaceErrorBoundaryProps = {
    children: ReactNode
}

function handleAppRenderError(error: Error, info: ErrorInfo) {
    console.error('应用顶层渲染失败。', error, info)
}

function AppCrashFallback() {
    return (
        <main className="app-error-state" role="alert">
            <section className="app-error-card">
                <span className="app-error-icon" aria-hidden="true">
                    <TriangleAlert size={22} strokeWidth={1.8} />
                </span>
                <div className="app-error-body">
                    <h1>应用界面暂时无法显示</h1>
                    <p>Praxis 发生意外的界面渲染异常，请刷新页面以恢复工作区。</p>
                    <div className="app-error-actions">
                        <button
                            className="app-error-reload"
                            type="button"
                            onClick={() => window.location.reload()}
                        >
                            <RefreshCw size={15} strokeWidth={1.9} aria-hidden="true" />
                            <span>刷新页面</span>
                        </button>
                    </div>
                </div>
            </section>
        </main>
    )
}

/** 应用最外层防白屏兜底边界：仅在未被局部边界拦截的顶层渲染崩溃时接管窗口。 */
export function WorkspaceErrorBoundary({ children }: WorkspaceErrorBoundaryProps) {
    return (
        <ErrorBoundary
            onError={handleAppRenderError}
            fallback={<AppCrashFallback />}
        >
            {children}
        </ErrorBoundary>
    )
}
