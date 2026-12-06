import { useEffect, useRef } from 'react'
import { FolderOpen, Layers, Menu, RefreshCw, X } from 'lucide-react'
import type { SubagentProgressSummary } from './useSessionPage'
import type { WorkspaceView } from './useProjectWorkspace'

export type WorkspaceSessionTab = {
    id: string
    title: string
    status: string
    disabled: boolean
    closing: boolean
}

export type WorkspaceHeaderProps = {
    activeView: WorkspaceView
    selectedSessionID: string
    tabs: WorkspaceSessionTab[]
    projectName?: string
    isNarrow: boolean
    navigationOpen: boolean
    busy: boolean
    refreshing: boolean
    canRefresh: boolean
    subagentSummary?: SubagentProgressSummary
    onSelectSession: (id: string) => void
    onRequestCloseSession: (id: string) => void
    onToggleNavigation: () => void
    onRefreshCatalog: () => void
    onOpenOverview?: () => void
}

/** 42px 一体化顶栏：窄窗目录入口、滚轮横滑多页签、非破坏性目录刷新与活动会话子代理进度入口。 */
export function WorkspaceHeader({
    activeView,
    selectedSessionID,
    tabs,
    projectName,
    isNarrow,
    navigationOpen,
    busy,
    refreshing,
    canRefresh,
    subagentSummary,
    onSelectSession,
    onRequestCloseSession,
    onToggleNavigation,
    onRefreshCatalog,
    onOpenOverview,
}: WorkspaceHeaderProps) {
    const tabsRef = useRef<HTMLDivElement>(null)
    const hasSubagents = Boolean(activeView === 'session' && subagentSummary && subagentSummary.total > 0 && onOpenOverview)
    const totalDenom = Math.max(1, subagentSummary?.total ?? 1)

    useEffect(() => {
        const area = tabsRef.current
        if (!area) return
        const handleWheel = (event: WheelEvent) => {
            if (Math.abs(event.deltaY) > Math.abs(event.deltaX) && area.scrollWidth > area.clientWidth) {
                area.scrollLeft += event.deltaY
                event.preventDefault()
            }
        }
        area.addEventListener('wheel', handleWheel, { passive: false })
        return () => area.removeEventListener('wheel', handleWheel)
    }, [])

    return (
        <header className="topbar">
            <nav className="topbar-tabs-area" ref={tabsRef} aria-label="已打开的会话与当前视图">
                {isNarrow && (
                    <button
                        className="icon-button topbar-menu-button"
                        type="button"
                        title={navigationOpen ? '关闭项目目录' : '打开项目目录'}
                        aria-label={navigationOpen ? '关闭项目目录' : '打开项目目录'}
                        aria-expanded={navigationOpen}
                        onClick={onToggleNavigation}
                    >
                        <Menu size={16} strokeWidth={1.9} aria-hidden="true" />
                    </button>
                )}

                {tabs.map((tab) => {
                    const isActive = activeView === 'session' && selectedSessionID === tab.id
                    return (
                        <div className="session-tab" key={tab.id} data-active={isActive} data-status={tab.status}>
                            <button
                                type="button"
                                className="session-tab-select"
                                disabled={tab.disabled}
                                aria-current={isActive ? 'page' : undefined}
                                onClick={() => onSelectSession(tab.id)}
                                title={tab.closing ? '正在关闭会话…' : tab.title}
                            >
                                {tab.status !== 'idle' && <span className={`session-tab-dot is-${tab.status}`} aria-hidden="true" />}
                                <span className="session-tab-label">{tab.title}</span>
                            </button>
                            <button
                                type="button"
                                className="icon-button session-tab-close"
                                disabled={tab.disabled}
                                onClick={() => onRequestCloseSession(tab.id)}
                                aria-label={`关闭会话页：${tab.title}`}
                                title="关闭会话页"
                            >
                                <X size={13} aria-hidden="true" />
                            </button>
                        </div>
                    )
                })}

                {activeView === 'project' && (
                    <>
                        {tabs.length > 0 && <span className="topbar-sep" aria-hidden="true" />}
                        <span className="topbar-page-tab is-active" aria-current="page">
                            <FolderOpen size={13} strokeWidth={1.9} aria-hidden="true" />
                            <span>项目概览{projectName ? ` · ${projectName}` : ''}</span>
                        </span>
                    </>
                )}

                {activeView === 'session' && tabs.length === 0 && (
                    <>
                        <span className="topbar-page-tab is-active" aria-current="page">
                            <Layers size={13} strokeWidth={1.9} aria-hidden="true" />
                            <span>工作台</span>
                        </span>
                        {!navigationOpen && (
                            <button
                                className="topbar-quick-nav"
                                type="button"
                                title="展开项目目录（Ctrl+K）"
                                onClick={onToggleNavigation}
                            >
                                <span>项目目录</span>
                                <kbd>Ctrl+K</kbd>
                            </button>
                        )}
                    </>
                )}
            </nav>

            <div className="topbar-right">
                <button
                    className="icon-button topbar-refresh-btn"
                    type="button"
                    title="刷新项目与会话目录（保留所有打开页签与草稿）"
                    aria-label="刷新项目与会话目录"
                    disabled={!canRefresh || refreshing}
                    onClick={onRefreshCatalog}
                >
                    <RefreshCw size={14} strokeWidth={1.9} className={refreshing ? 'is-spinning' : undefined} aria-hidden="true" />
                </button>

                {hasSubagents && subagentSummary && onOpenOverview ? (
                    <button
                        className="topbar-progress-btn"
                        type="button"
                        title="点击切换到右侧「总览」面板"
                        aria-label={`子代理进度 ${subagentSummary.done} / ${subagentSummary.total}，点击打开总览`}
                        onClick={onOpenOverview}
                    >
                        <i className={`dot ${subagentSummary.live > 0 ? 'live' : ''}`} aria-hidden="true" />
                        <span className="topbar-mini-bar" aria-hidden="true">
                            {subagentSummary.done > 0 && <i className="is-done" style={{ width: `${(subagentSummary.done / totalDenom) * 100}%` }} />}
                            {subagentSummary.live > 0 && <i className="is-live" style={{ width: `${(subagentSummary.live / totalDenom) * 100}%` }} />}
                            {subagentSummary.failed > 0 && <i className="is-fail" style={{ width: `${(subagentSummary.failed / totalDenom) * 100}%` }} />}
                        </span>
                        <span className="topbar-progress-ratio">{subagentSummary.done}/{subagentSummary.total}</span>
                        <span className="topbar-progress-detail">
                            {subagentSummary.live > 0 ? `${subagentSummary.live} 运行` : '已就绪'}
                            {subagentSummary.failed > 0 ? ` · ${subagentSummary.failed} 异常` : ''}
                        </span>
                    </button>
                ) : (
                    <div className="status topbar-status">
                        <i className={`dot ${busy || refreshing ? 'live' : ''}`} aria-hidden="true" />
                        <span>{refreshing ? '刷新中' : busy ? '处理中' : '已就绪'}</span>
                    </div>
                )}
            </div>
        </header>
    )
}
