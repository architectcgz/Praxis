import { FolderPlus, GitBranch, ListOrdered, ShieldCheck, Terminal } from 'lucide-react'

type SessionEmptyStateProps = {
    sessionsCount: number
    projectsCount?: number
    onOpenProject?: () => void
}

export function SessionEmptyState({ sessionsCount, projectsCount = 0, onOpenProject }: SessionEmptyStateProps) {
    const hasExistingSessions = sessionsCount > 0
    const hasProjects = projectsCount > 0

    return (
        <div className="session-empty-container">
            <div className="session-empty-hero">
                <div className="session-empty-icon" aria-hidden="true">
                    <Terminal size={24} strokeWidth={1.7} />
                </div>
                <span className="empty-kicker">PRAXIS · 本地多 AGENT 工作台</span>
                <h1 className="session-empty-title">
                    {!hasProjects ? '绑定项目目录，开始编排任务' : hasExistingSessions ? '选择或新建会话' : '在项目中新建会话'}
                </h1>
                <p className="session-empty-description">
                    以本地项目目录为执行边界，由主代理推进任务并受控调用工具，同时可委派上下文隔离的只读子代理并行分析并汇总结果。
                </p>
            </div>

            <div className="session-empty-features">
                <div className="session-empty-feature">
                    <div className="session-empty-feature-icon" aria-hidden="true">
                        <GitBranch size={18} strokeWidth={1.8} />
                    </div>
                    <div className="session-empty-feature-content">
                        <h2 className="session-empty-feature-title">最小权限子代理协作</h2>
                        <p className="session-empty-feature-text">
                            主代理拆解任务并委派只读子代理并行处理，子代理上下文独立且随主任务同步收尾。
                        </p>
                    </div>
                </div>

                <div className="session-empty-feature">
                    <div className="session-empty-feature-icon" aria-hidden="true">
                        <ShieldCheck size={18} strokeWidth={1.8} />
                    </div>
                    <div className="session-empty-feature-content">
                        <h2 className="session-empty-feature-title">主代理分级审批闸口</h2>
                        <p className="session-empty-feature-text">
                            文件补丁与终端命令按 ask / auto / bypass 策略执行，高风险操作以冻结全文固定在输入区上方确认。
                        </p>
                    </div>
                </div>

                <div className="session-empty-feature">
                    <div className="session-empty-feature-icon" aria-hidden="true">
                        <ListOrdered size={18} strokeWidth={1.8} />
                    </div>
                    <div className="session-empty-feature-content">
                        <h2 className="session-empty-feature-title">全量历史与消耗统计</h2>
                        <p className="session-empty-feature-text">
                            对话、工具操作与累计消耗按物理偏移可靠落盘；本地配置文件修改后重启应用生效。
                        </p>
                    </div>
                </div>
            </div>

            <div className="session-empty-action">
                {!hasProjects && onOpenProject ? (
                    <button className="session-empty-cta" type="button" onClick={onOpenProject}>
                        <FolderPlus size={16} strokeWidth={1.8} aria-hidden="true" />
                        <span>新建项目</span>
                    </button>
                ) : (
                    <div className="session-empty-hint">
                        <span>点左侧项目图标或按</span>
                        <kbd className="session-empty-kbd">Ctrl+K</kbd>
                        <span>{hasExistingSessions ? '选择或新建会话' : '在项目中新建会话'}</span>
                        <span className="session-empty-sep" aria-hidden="true">·</span>
                        <span>会话内输入</span>
                        <kbd className="session-empty-kbd">/</kbd>
                        <span>可使用 /new 快捷新建会话</span>
                    </div>
                )}
            </div>
        </div>
    )
}
