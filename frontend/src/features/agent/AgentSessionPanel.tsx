import { useSyncExternalStore, type ReactNode } from 'react'
import { AsyncStateView } from '../../components/ui'
import type { PendingApproval } from '../../api'
import type { AgentHistory, AgentOutputSource, ApprovalResolutionState, SessionAgent, SessionStore } from '../session/sessionStore'
import { AgentConversation } from './AgentConversation'
import { ToolApprovalsProvider } from './ToolApprovals'
import type { AgentDirectory } from './types'

export type AgentSessionPanelProps = {
    store: SessionStore
    submissionRevision: number
    agent: SessionAgent
    history?: AgentHistory
    agentDirectory?: AgentDirectory
    pendingApprovals: PendingApproval[]
    approvalStates: Record<string, ApprovalResolutionState>
    outputStore: AgentOutputSource
    onOpenSubagent: (id: string) => void
    onLoadEarlier: () => Promise<void>
    onRetryHistory: () => Promise<void>
    busy: boolean
    disabled?: boolean
    composer: ReactNode
}

/** 主代理面板：仅局部订阅高频流式输出，挂载唯一主代理审批闸口与对话流。 */
export function AgentSessionPanel({
    store,
    submissionRevision,
    agent,
    history,
    agentDirectory,
    pendingApprovals,
    approvalStates,
    outputStore,
    onOpenSubagent,
    onLoadEarlier,
    onRetryHistory,
    busy,
    disabled = false,
    composer,
}: AgentSessionPanelProps) {
    const { streamingOutputs } = useSyncExternalStore(outputStore.subscribeOutput, outputStore.getOutput)

    if (!history || history.status === 'loading') {
        return <AsyncStateView state={{ status: 'loading', label: '加载对话历史中' }} />
    }
    if (history.status === 'error') {
        return (
            <AsyncStateView
                state={{
                    status: 'error',
                    title: '无法加载对话历史',
                    error: history.error,
                    onRetry: () => void onRetryHistory(),
                    retryLabel: '重试加载',
                }}
            />
        )
    }

    return (
        <ToolApprovalsProvider
            store={store}
            pendingApprovals={pendingApprovals}
            approvalStates={approvalStates}
            disabled={disabled}
        >
            <AgentConversation
                key={`${agent.sessionId}:${agent.id}`}
                submissionRevision={submissionRevision}
                agent={agent}
                history={history}
                agentDirectory={agentDirectory}
                streamingOutput={streamingOutputs[agent.id] || null}
                showApprovalGate
                busy={busy}
                onOpenSubagent={onOpenSubagent}
                onLoadEarlier={onLoadEarlier}
                onRetryHistory={onRetryHistory}
                composer={composer}
            />
        </ToolApprovalsProvider>
    )
}
