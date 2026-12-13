import {
    ArchiveRestore,
    CalendarClock,
    FolderOpen,
    LoaderCircle,
    MessageSquare,
    MessageSquarePlus,
    Pencil,
    Trash2,
} from 'lucide-react'
import type { AppError, Project, Session } from '../../api'
import { AsyncStateView, DateTime, type AsyncViewState } from '../../components/ui'
import { CopyIconButton } from '../agent/output/CopyIconButton'

export type ProjectOverviewProps = {
    project: Project
    sessions: Session[]
    sessionsLoading: boolean
    sessionsLoaded: boolean
    sessionsHasMore: boolean
    sessionsLoadingMore: boolean
    sessionsError: AppError | null
    selectedSessionID: string
    openedSessionIDs: readonly string[]
    openTabCount: number
    closingSessionIds: ReadonlySet<string>
    deletingSessionIds: ReadonlySet<string>
    deleting: boolean
    updating: boolean
    busy: boolean
    onSelectSession: (projectId: string, sessionId: string, title?: string) => void
    onOpenSession: (project: Project) => void
    onEditProject: (project: Project) => void
    onRestoreProject: (project: Project) => void
    onRequestDeleteProject: (project: Project) => void
    onLoadMoreSessions: () => void
    onRetrySessions: () => void
}

/**
 * 项目概览页：
 * - 按当前项目独立分页展示会话并支持按需续页；
 * - 归档项目展示只读说明与一键恢复启用入口，有关联页签时明确提示归档/删除须先手动关闭页签。
 */
export function ProjectOverview({
    project,
    sessions,
    sessionsLoading,
    sessionsLoaded,
    sessionsHasMore,
    sessionsLoadingMore,
    sessionsError,
    selectedSessionID,
    openedSessionIDs,
    openTabCount,
    closingSessionIds,
    deletingSessionIds,
    deleting,
    updating,
    busy,
    onSelectSession,
    onOpenSession,
    onEditProject,
    onRestoreProject,
    onRequestDeleteProject,
    onLoadMoreSessions,
    onRetrySessions,
}: ProjectOverviewProps) {
    const latestSession = sessions[0]
    const openedSet = new Set(openedSessionIDs)
    const archived = project.state === 'archived'
    const projectMutating = deleting || updating
    const canCreateSession = !archived && !projectMutating && !busy
    const countLabel = sessionsLoaded
        ? `${sessions.length}${sessionsHasMore ? '+' : ''}`
        : '—'

    const sessionsState: AsyncViewState = sessionsLoading && !sessionsLoaded
        ? {
            status: 'loading',
            label: '正在加载项目会话',
        }
        : sessionsError && sessions.length === 0
            ? {
                status: 'error',
                title: '加载会话列表失败',
                error: sessionsError,
                onRetry: onRetrySessions,
                retryLabel: '重试加载',
            }
            : sessions.length === 0
                ? {
                    status: 'empty',
                    content: <p className="muted-copy">这个项目还没有会话。</p>,
                }
                : { status: 'ready' }

    return (
        <div className="scroll-region">
            <section className="page project-overview" aria-labelledby="project-overview-title">
                <header className="project-overview-header">
                    <div className="project-overview-title-row">
                        <div className="project-overview-icon" aria-hidden="true">
                            <FolderOpen size={20} strokeWidth={1.8} />
                        </div>
                        <div>
                            <div className="project-overview-kicker-row">
                                <span className="section-label">项目概览</span>
                                <span className={`project-overview-state-badge is-${project.state}`}>
                                    {archived ? '已归档' : '已启用'}
                                </span>
                                {updating && <span className="project-overview-state-badge is-updating">更新中…</span>}
                                {deleting && <span className="project-overview-state-badge is-deleting">删除中…</span>}
                            </div>
                            <h1 id="project-overview-title">{project.name}</h1>
                        </div>
                    </div>
                    <div className="project-overview-actions">
                        {archived ? (
                            <button
                                className="quiet-button project-overview-action"
                                type="button"
                                disabled={projectMutating || busy}
                                onClick={() => onRestoreProject(project)}
                            >
                                <ArchiveRestore size={15} strokeWidth={1.8} aria-hidden="true" />
                                <span>{updating ? '恢复中…' : '恢复启用'}</span>
                            </button>
                        ) : (
                            <button
                                className="quiet-button project-overview-action"
                                type="button"
                                disabled={!canCreateSession}
                                title="新建会话"
                                onClick={() => onOpenSession(project)}
                            >
                                <MessageSquarePlus size={16} strokeWidth={1.8} aria-hidden="true" />
                                <span>新建会话</span>
                            </button>
                        )}
                        <button
                            className="quiet-button"
                            type="button"
                            disabled={projectMutating || busy}
                            onClick={() => onEditProject(project)}
                        >
                            <Pencil size={15} strokeWidth={1.8} aria-hidden="true" />
                            <span>编辑项目</span>
                        </button>
                        <button
                            className="quiet-button project-overview-delete"
                            type="button"
                            disabled={projectMutating || busy}
                            title={openTabCount > 0 ? `仍有 ${openTabCount} 个关联页签未关闭，删除前须先关闭` : '删除项目'}
                            onClick={() => onRequestDeleteProject(project)}
                        >
                            <Trash2 size={15} strokeWidth={1.8} aria-hidden="true" />
                            <span>{deleting ? '删除中…' : '删除项目'}</span>
                        </button>
                    </div>
                </header>

                {project.path && (
                    <div className="project-overview-path">
                        <FolderOpen size={15} strokeWidth={1.8} aria-hidden="true" />
                        <span>{project.path}</span>
                        <CopyIconButton
                            className="message-copy-button"
                            copiedLabel="项目路径已复制"
                            label="复制项目目录路径"
                            getText={() => project.path}
                        />
                    </div>
                )}

                {archived && (
                    <div className="project-overview-notice" role="note">
                        已归档的项目只能浏览历史，不能新建会话、提交输入或修改审批。
                        点击“恢复启用”后，已打开的页签可直接恢复操作。
                    </div>
                )}

                {openTabCount > 0 && (
                    <div className="project-overview-notice is-info" role="note">
                        归档或删除项目前，请先关闭该项目已打开的 {openTabCount} 个会话页签。
                    </div>
                )}

                <div className="project-overview-stats" aria-label="项目统计">
                    <div><strong>{countLabel}</strong><span>个会话</span></div>
                    <div>
                        <strong>
                            <DateTime
                                value={latestSession?.updatedAt ?? project.updatedAt}
                                format="date"
                                fallback="暂无"
                            />
                        </strong>
                        <span>最近活动</span>
                    </div>
                </div>

                <section className="project-overview-section" aria-labelledby="project-sessions-title">
                    <div className="project-overview-section-heading">
                        <div>
                            <MessageSquare size={17} strokeWidth={1.8} aria-hidden="true" />
                            <h2 id="project-sessions-title">会话列表</h2>
                        </div>
                        <span>{countLabel}</span>
                    </div>
                    <AsyncStateView state={sessionsState} compact>
                        <div className="project-overview-sessions">
                            {sessions.map((session) => {
                                const closing = closingSessionIds.has(session.id)
                                const sessionDeleting = deletingSessionIds.has(session.id)
                                const rowDisabled = projectMutating || closing || sessionDeleting
                                return (
                                    <button
                                        className={`project-overview-session ${session.id === selectedSessionID ? 'selected' : ''}`}
                                        key={session.id}
                                        type="button"
                                        disabled={rowDisabled}
                                        onClick={() => onSelectSession(project.id, session.id, session.title)}
                                    >
                                        <span className="project-overview-session-copy">
                                            <strong>{session.title || '未命名会话'}</strong>
                                            <small>
                                                <DateTime value={session.updatedAt} format="date" fallback="暂无" />
                                                {' · '}<code>{session.id}</code>
                                            </small>
                                        </span>
                                        {closing ? (
                                            <span className="session-state-chip">正在关闭</span>
                                        ) : sessionDeleting ? (
                                            <span className="session-state-chip is-danger">正在删除</span>
                                        ) : openedSet.has(session.id) ? (
                                            <span className="project-overview-session-open">已打开</span>
                                        ) : null}
                                        <CalendarClock size={16} strokeWidth={1.8} aria-hidden="true" />
                                    </button>
                                )
                            })}
                        </div>
                        {sessionsError && sessions.length > 0 && (
                            <div className="project-sessions-error" role="alert">
                                <span>{sessionsError.message}</span>
                                <button type="button" className="quiet-button" onClick={onRetrySessions}>重试加载</button>
                            </div>
                        )}
                        {sessionsHasMore && (
                            <div className="project-overview-load-more">
                                <button
                                    className="quiet-button"
                                    type="button"
                                    disabled={sessionsLoadingMore}
                                    onClick={onLoadMoreSessions}
                                >
                                    {sessionsLoadingMore && (
                                        <LoaderCircle size={14} className="is-spinning" aria-hidden="true" />
                                    )}
                                    <span>{sessionsLoadingMore ? '正在加载更多会话…' : '加载更多会话'}</span>
                                </button>
                            </div>
                        )}
                    </AsyncStateView>
                </section>
            </section>
        </div>
    )
}
