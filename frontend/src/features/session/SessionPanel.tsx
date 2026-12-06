import type { ReactNode } from 'react'
import type { AppError } from '../../api'
import { AsyncStateView, type AsyncViewState } from '../../components/ui'
import { SessionEmptyState } from './SessionEmptyState'

export type SessionPanelProps = {
    loading: boolean
    error?: AppError | null
    onRetry?: () => void
    hasSession: boolean
    sessionsCount: number
    projectsCount?: number
    onOpenProject?: () => void
    children?: ReactNode
}

/** 会话视图外壳：经 AsyncStateView 明确区分加载中、加载失败+就地重试（含损坏/不兼容版本保护）、空工作区与已打开内容。 */
export function SessionPanel({
    loading,
    error,
    onRetry,
    hasSession,
    sessionsCount,
    projectsCount = 0,
    onOpenProject,
    children,
}: SessionPanelProps) {
    if (hasSession) {
        return <section className="session-panel">{children}</section>
    }

    const viewState: AsyncViewState = loading
        ? {
            status: 'loading',
            label: '正在打开会话并恢复历史',
        }
        : error
            ? {
                status: 'error',
                error,
                title: '无法打开会话',
                onRetry,
                retryLabel: '重新打开会话',
            }
            : {
                status: 'empty',
                content: (
                    <div className="scroll-region">
                        <section className="page session-empty-state">
                            <SessionEmptyState
                                sessionsCount={sessionsCount}
                                projectsCount={projectsCount}
                                onOpenProject={onOpenProject}
                            />
                        </section>
                    </div>
                ),
            }

    return <AsyncStateView state={viewState} />
}
