import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Activity, CircleAlert, X } from 'lucide-react'
import { ErrorBoundary, RenderFallback, Toast } from '../../components/ui'
import type { ModelCatalog } from '../../api'
import { AgentSessionPanel } from '../agent/AgentSessionPanel'
import { AgentTaskInput } from '../agent/AgentTaskInput'
import { formatUsageSummary } from '../agent/modelUsage'
import type { AgentDirectory } from '../agent/types'
import { SubagentDeck } from '../agent/SubagentDeck'
import { SessionPanel } from '../session/SessionPanel'
import { useSessionPage, type SubagentProgressSummary } from './useSessionPage'
import { ProjectIdContext } from '../agent/output/MarkdownViews'
import { WORKSPACE_COMMANDS } from './useWorkspaceCommands'

export type SessionPageControls = {
    title: string
    projectID: string
    busy: boolean
    activeRun: boolean
    status: string
    subagentSummary: SubagentProgressSummary
    close: () => Promise<boolean>
    openOverview: () => void
}

export type SessionWorkspaceProps = {
    sessionID: string
    projectID: string
    readOnly: boolean
    title?: string
    projectName?: string
    catalog: ModelCatalog | null
    active: boolean
    disabled: boolean
    sessionsCount: number
    projectsCount: number
    onOpenProject: () => void
    createNewSession: (projectID: string) => Promise<boolean>
    onStateChange: (id: string, controls: SessionPageControls) => void
}

/**
 * 单会话页签保活容器：
 * - 非活动页签通过 hidden={!active} 保持挂载，保活独立草稿、模型选择与后台实时事件同步；
 * - 错误横幅与 Toast 均渲染在 #root 内，受 Overlay 的 #root inert 完整焦点隔离。
 */
export function SessionWorkspace({
    sessionID,
    projectID,
    title,
    readOnly,
    projectName,
    catalog,
    active,
    disabled,
    sessionsCount,
    projectsCount,
    onOpenProject,
    createNewSession,
    onStateChange,
}: SessionWorkspaceProps) {
    const page = useSessionPage({
        sessionID,
        projectID,
        catalog,
        disabled: disabled || readOnly,
        createNewSession,
    })
    const inputRef = useRef<HTMLTextAreaElement>(null)
    const [deckCollapsed, setDeckCollapsed] = useState(false)

    const { agent, taskInput, busy, close, status, subagentSummary, mainActive, effectiveProjectID } = page
    const { selectAgent, primaryAgent, primaryAgentId } = agent
    const effectiveTitle = agent.session?.title || title || ''

    const agentDirectory = useMemo<AgentDirectory>(
        () => Object.fromEntries(agent.agents.map((item) => [
            item.id,
            { name: item.name, active: Boolean(item.run.activeRunId) || item.run.status === 'executing' || item.run.status === 'waiting' },
        ])),
        [agent.agents],
    )

    const hasSubagents = agent.subagents.length > 0
    const showDeck = hasSubagents && !deckCollapsed
    const rightView: 'overview' | string = agent.selectedAgentId && agent.selectedAgentId !== primaryAgentId
        ? agent.selectedAgentId
        : 'overview'

    const openOverview = useCallback(() => {
        setDeckCollapsed(false)
        if (primaryAgentId) selectAgent(primaryAgentId)
    }, [primaryAgentId, selectAgent])

    const openSubagent = useCallback((id: string) => {
        if (!id || id === primaryAgentId) {
            openOverview()
            return
        }
        setDeckCollapsed(false)
        selectAgent(id)
    }, [openOverview, primaryAgentId, selectAgent])

    const closeDeck = useCallback(() => {
        setDeckCollapsed(true)
        if (primaryAgentId) selectAgent(primaryAgentId)
    }, [primaryAgentId, selectAgent])

    useEffect(() => {
        onStateChange(sessionID, {
            title: effectiveTitle,
            projectID: effectiveProjectID,
            busy,
            activeRun: mainActive || subagentSummary.live > 0,
            status,
            subagentSummary,
            close,
            openOverview,
        })
    }, [
        sessionID,
        effectiveTitle,
        effectiveProjectID,
        busy,
        mainActive,
        status,
        subagentSummary,
        close,
        openOverview,
        onStateChange,
    ])

    const sessionUsage = useMemo(
        () => formatUsageSummary(
            agent.sessionTotals.usage,
            agent.sessionTotals.modelRequests,
            '会话全量累计用量（主代理 + 全部子代理）',
        ),
        [agent.sessionTotals.modelRequests, agent.sessionTotals.usage],
    )

    const bannerHost = document.getElementById('root') ?? document.body
    const hasLoadedSession = Boolean(agent.session && primaryAgent)

    return (
        <div className="session-workspace" hidden={!active}>
            {active && page.feedback?.kind === 'error' && createPortal(
                <div className="error-banner" role="alert" aria-atomic="true">
                    <span className="error-banner-message">
                        <CircleAlert size={18} strokeWidth={1.8} aria-hidden="true" />
                        <span>{page.feedback.message}</span>
                    </span>
                    <div className="error-banner-actions">
                        <button
                            className="icon-button error-banner-close"
                            type="button"
                            title="关闭提示"
                            aria-label="关闭错误提示"
                            onClick={page.clearFeedback}
                        >
                            <X size={15} strokeWidth={1.8} aria-hidden="true" />
                        </button>
                    </div>
                </div>,
                bannerHost,
            )}

            <div className="workbench-sheets">
                <ProjectIdContext value={effectiveProjectID}>
                <main className={`main-panel workbench-sheet ${showDeck ? 'main-sheet' : ''}`}>
                    {hasLoadedSession && primaryAgent && (
                        <div className="workbench-sheet-head">
                            <div className="workbench-sheet-head-left">
                                <span className={`deck-dot ${mainActive ? 'is-live' : 'is-done'}`} aria-hidden="true" />
                                <strong className="workbench-sheet-title">{primaryAgent.name}</strong>
                                <span className="workbench-sheet-subtitle">
                                    {readOnly ? '只读' : page.submitting ? '正在提交…' : '主对话与任务编排'}
                                </span>
                            </div>
                            <div className="workbench-sheet-head-right">
                                {projectName && <span className="workbench-sheet-meta">{projectName}</span>}
                                {hasSubagents && !showDeck && (
                                    <button className="quiet-button workbench-reopen-deck" type="button" onClick={openOverview}>
                                        <Activity size={13} strokeWidth={1.9} aria-hidden="true" />
                                        <span>展开子代理总览 ({subagentSummary.done}/{subagentSummary.total})</span>
                                    </button>
                                )}
                            </div>
                        </div>
                    )}

                    <SessionPanel
                        loading={page.sessionLoading}
                        error={page.sessionError}
                        onRetry={disabled ? undefined : () => void page.reloadSession()}
                        hasSession={hasLoadedSession}
                        sessionsCount={sessionsCount}
                        projectsCount={projectsCount}
                        onOpenProject={onOpenProject}
                    >
                        {hasLoadedSession && primaryAgent && (
                            <AgentSessionPanel
                                address={page.address}
                                submissionRevision={page.submissionRevision}
                                agent={primaryAgent}
                                history={agent.primaryHistory}
                                agentDirectory={agentDirectory}
                                pendingApprovals={agent.pendingApprovals}
                                approvalStates={agent.approvalStates}
                                onOpenSubagent={openSubagent}
                                onLoadEarlier={agent.loadPrimaryEarlier}
                                onRetryHistory={agent.retryPrimaryHistory}
                                busy={page.busy}
                                disabled={disabled || readOnly}
                                composer={(
                                    <AgentTaskInput
                                        inputRef={inputRef}
                                        sessionId={sessionID}
                                        approvalState={agent.approvalState}
                                        onChangeApprovalMode={page.changeApprovalMode}
                                        active={mainActive}
                                        readOnly={readOnly}
                                        input={taskInput.input}
                                        setInput={taskInput.setInput}
                                        providers={taskInput.providers}
                                        providerModels={taskInput.providerModels}
                                        selectedProvider={taskInput.selectedProvider}
                                        selectedModel={taskInput.selectedModel}
                                        reasoning={taskInput.reasoning}
                                        busy={page.busy}
                                        disabled={disabled || readOnly}
                                        stopping={page.mainStopping}
                                        onSend={() => void page.submitInput()}
                                        onStop={() => void page.stopMain()}
                                        onModelChange={taskInput.selectModel}
                                        onReasoningChange={taskInput.selectReasoning}
                                        commands={WORKSPACE_COMMANDS}
                                        onCommand={page.runCommand}
                                    />
                                )}
                            />
                        )}
                    </SessionPanel>

                    {hasLoadedSession && (
                        <footer className="workbench-sheet-footer">
                            <span className="workbench-footer-hint">
                                {readOnly ? '项目启用后可发送消息和修改审批模式' : 'Enter 发送 · Shift+Enter 换行'}
                            </span>
                            {agent.sessionTotals.modelRequests > 0 && (
                                <div className="usage-inline" title={sessionUsage.details} aria-label={sessionUsage.details}>
                                    <span>会话总计 <strong>{sessionUsage.totalLabel}</strong></span>
                                    <span>输入 {sessionUsage.inputLabel}</span>
                                    <span>输出 {sessionUsage.outputLabel}</span>
                                    {sessionUsage.cacheRate !== null && (
                                        <span className="usage-cache-rate">缓存 {sessionUsage.cacheRate}%</span>
                                    )}
                                </div>
                            )}
                        </footer>
                    )}
                </main>

                {showDeck && hasLoadedSession && (
                    <ErrorBoundary
                        resetKeys={[rightView]}
                        onError={(error, info) => {
                            console.error('子代理面板渲染失败。', { sessionId: sessionID, view: rightView }, error, info)
                        }}
                        fallback={({ reset }) => (
                            <aside className="workbench-sheet right-sheet subagent-deck" aria-label="子代理协作总览与只读详情">
                                <RenderFallback
                                    title="子代理面板显示异常"
                                    description="子代理视图发生意外的界面渲染异常，不影响左侧主对话与任务输入。"
                                    onRetry={reset}
                                    extraActions={(
                                        <button className="quiet-button" type="button" onClick={closeDeck}>
                                            <span>收起面板</span>
                                        </button>
                                    )}
                                />
                            </aside>
                        )}
                    >
                        <SubagentDeck
                            subagents={agent.subagents}
                            address={page.address}
                            agentDirectory={agentDirectory}
                            activeView={rightView}
                            inspectedSubagent={agent.inspectedSubagent}
                            inspectedHistory={agent.inspectedHistory}
                            stoppingAgentIds={page.stoppingAgentIds}
                            disabled={disabled}
                            onSelectOverview={openOverview}
                            onSelectSubagent={openSubagent}
                            onCloseDeck={closeDeck}
                            onStopSubagent={(agentId, runId) => void page.stopSubagent(agentId, runId)}
                            onLoadEarlier={agent.loadSubagentEarlier}
                            onRetryHistory={agent.retrySubagentHistory}
                        />
                    </ErrorBoundary>
                )}
                </ProjectIdContext>
            </div>
            {active && (
                <Toast
                    message={page.feedback?.kind === 'notice' ? page.feedback.message : ''}
                    onDismiss={page.clearNotice}
                />
            )}
        </div>
    )
}
