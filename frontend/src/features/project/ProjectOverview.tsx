import { CalendarClock, FolderOpen, MessageSquare, MessageSquarePlus, Pencil, Trash2 } from 'lucide-react'
import { CopyIconButton } from '../agent/output/CopyIconButton'
import type { ProjectGroup } from './types'

export type ProjectOverviewProps = {
    project: ProjectGroup
    selectedSessionID: string
    openedSessionIDs?: string[]
    closingSessionIds: ReadonlySet<string>
    deleting: boolean
    busy: boolean
    onSelectSession: (id: string) => void
    onOpenSession: (project: ProjectGroup) => void
    onEditProject: (project: ProjectGroup) => void
    onRequestDeleteProject: (project: ProjectGroup) => void
}

/** 项目概览页：只读展示路径与活跃/归档状态，archived 或 deleting 时禁用新建会话，提供编辑与级联删除入口。 */
export function ProjectOverview({
    project,
    selectedSessionID,
    openedSessionIDs = [],
    closingSessionIds,
    deleting,
    busy,
    onSelectSession,
    onOpenSession,
    onEditProject,
    onRequestDeleteProject,
}: ProjectOverviewProps) {
    const latestSession = project.sessions[0]
    const openedSet = new Set(openedSessionIDs)
    const archived = project.state === 'archived'
    const canCreateSession = !archived && !deleting && !busy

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
                                {deleting && <span className="project-overview-state-badge is-deleting">删除中…</span>}
                            </div>
                            <h1 id="project-overview-title">{project.name}</h1>
                        </div>
                    </div>
                    <div className="project-overview-actions">
                        <button
                            className="quiet-button project-overview-action"
                            type="button"
                            disabled={!canCreateSession}
                            title={archived ? '已归档项目不可新建会话，请先在编辑项目中恢复启用' : '新建会话'}
                            onClick={() => onOpenSession(project)}
                        >
                            <MessageSquarePlus size={16} strokeWidth={1.8} aria-hidden="true" />
                            <span>新建会话</span>
                        </button>
                        <button
                            className="quiet-button"
                            type="button"
                            disabled={deleting || busy}
                            onClick={() => onEditProject(project)}
                        >
                            <Pencil size={15} strokeWidth={1.8} aria-hidden="true" />
                            <span>编辑项目</span>
                        </button>
                        <button
                            className="quiet-button project-overview-delete"
                            type="button"
                            disabled={deleting || busy}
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
                        该项目当前处于归档状态（archived）：可以只读查看历史会话，无法新建会话或发起项目内工具操作。
                    </div>
                )}

                <div className="project-overview-stats" aria-label="项目统计">
                    <div><strong>{project.sessions.length}</strong><span>个会话</span></div>
                    <div><strong>{latestSession ? formatDate(latestSession.updatedAt) : '暂无'}</strong><span>最近活动</span></div>
                </div>

                <section className="project-overview-section" aria-labelledby="project-sessions-title">
                    <div className="project-overview-section-heading">
                        <div>
                            <MessageSquare size={17} strokeWidth={1.8} aria-hidden="true" />
                            <h2 id="project-sessions-title">会话列表</h2>
                        </div>
                        <span>{project.sessions.length}</span>
                    </div>
                    {project.sessions.length > 0 ? (
                        <div className="project-overview-sessions">
                            {project.sessions.map((session) => {
                                const rowDisabled = deleting || closingSessionIds.has(session.id)
                                return (
                                    <button
                                        className={`project-overview-session ${session.id === selectedSessionID ? 'selected' : ''}`}
                                        key={session.id}
                                        type="button"
                                        disabled={rowDisabled}
                                        onClick={() => onSelectSession(session.id)}
                                    >
                                        <span className="project-overview-session-copy">
                                            <strong>{session.title || '未命名会话'}</strong>
                                            <small>{formatDate(session.updatedAt)} · <code>{session.id}</code></small>
                                        </span>
                                        {openedSet.has(session.id) && <span className="project-overview-session-open">已打开</span>}
                                        <CalendarClock size={16} strokeWidth={1.8} aria-hidden="true" />
                                    </button>
                                )
                            })}
                        </div>
                    ) : (
                        <p className="muted-copy">这个项目还没有会话。</p>
                    )}
                </section>
            </section>
        </div>
    )
}

function formatDate(value: string) {
    const date = new Date(value)
    if (Number.isNaN(date.getTime())) return '暂无'
    return new Intl.DateTimeFormat('zh-CN', { year: 'numeric', month: 'short', day: 'numeric' }).format(date)
}
