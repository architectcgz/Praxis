import { createContext, useCallback, useContext, useMemo, type ReactNode } from 'react'
import { AlertCircle, Check, Info, LoaderCircle, ShieldAlert, X } from 'lucide-react'
import {
    resolveApproval,
    type PendingApproval,
} from '../../api'
import { toAppError } from '../../shared/errors'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { approvalKey, type ApprovalResolutionState, type SessionData } from '../session/applySessionEvent'
import { sessionKeys, type SessionAddress } from '../session/sessionQueries'
import { formatRawJsonText } from './output/tools/definition'
import { resolveToolCall } from './output/tools/registry'

type ApprovalContextValue = {
    pendingApprovals: PendingApproval[]
    approvalStates: Record<string, ApprovalResolutionState>
    disabled: boolean
    decide: (pending: PendingApproval, approved: boolean) => Promise<void>
}

const ToolApprovalsContext = createContext<ApprovalContextValue | null>(null)

/** 裁决回执只更新仍在等待的卡片，不能复活已由事件移除的审批。 */
export function ToolApprovalsProvider({
    address,
    pendingApprovals,
    approvalStates,
    disabled = false,
    children,
}: {
    address: SessionAddress
    pendingApprovals: PendingApproval[]
    approvalStates: Record<string, ApprovalResolutionState>
    disabled?: boolean
    children: ReactNode
}) {
    const client = useQueryClient()
    const { mutateAsync } = useMutation({ mutationFn: resolveApproval })
    const decide = useCallback(async (pending: PendingApproval, approved: boolean) => {
        if (disabled) return
        const key = approvalKey(pending.runId, pending.callId)
        const snapshot = sessionKeys.snapshot(address)
        const update = (state: ApprovalResolutionState) => client.setQueryData<SessionData>(snapshot, (current) => {
            if (!current?.pendingApprovals.includes(pending)) return
            return { ...current, approvalStates: { ...current.approvalStates, [key]: state } }
        })
        if (client.getQueryData<SessionData>(snapshot)?.approvalStates[key]?.resolving) return
        if (!update({ resolving: true })) return
        try {
            await mutateAsync({
                projectId: address.projectId,
                sessionId: pending.sessionId,
                agentId: pending.agentId,
                runId: pending.runId,
                callId: pending.callId,
                approved,
            })
            update({ resolving: false })
        } catch (reason) {
            update({ resolving: false, error: toAppError(reason) })
        }
    }, [address, client, disabled, mutateAsync])

    const value = useMemo<ApprovalContextValue>(
        () => ({ pendingApprovals, approvalStates, disabled, decide }),
        [pendingApprovals, approvalStates, disabled, decide],
    )
    return <ToolApprovalsContext value={value}>{children}</ToolApprovalsContext>
}

/** 供活动账本按 (runId, callId) 匹配主代理待审批项，读取后端冻结原文参数。 */
export function useToolApproval(runId: string, callId?: string) {
    const ctx = useContext(ToolApprovalsContext)
    if (!ctx) return null
    const pendingApproval = runId && callId
        ? ctx.pendingApprovals.find((item) => item.runId === runId && item.callId === callId)
        : undefined
    return { pendingApproval }
}

/** 仅主代理输入区上方的唯一审批闸口：完整展示冻结命令/补丁差异与纯文本 AI 风险提示。 */
export function ApprovalGate() {
    const ctx = useContext(ToolApprovalsContext)
    const pending = ctx?.pendingApprovals[0]
    if (!ctx || !pending) return null

    const total = ctx.pendingApprovals.length
    const key = approvalKey(pending.runId, pending.callId)
    const state = ctx.approvalStates[key]
    const resolving = Boolean(state?.resolving)
    const buttonsDisabled = ctx.disabled || resolving
    const errorMessage = state?.error?.message ?? ''

    const resolved = resolveToolCall(
        { name: pending.name, input: pending.input },
        undefined,
        'awaiting_approval',
    )
    const approvalDetails = resolved.getApprovalDetails()
    const customPreview = resolved.renderApprovalPreview()
    const summary = resolved.summary || pending.name

    return (
        <section className="approval-gate" aria-label="主代理工具审批" aria-busy={resolving}>
            <div className="approval-gate-box">
                <div className="approval-gate-head">
                    <ShieldAlert size={14} aria-hidden="true" />
                    <strong>需要人工确认</strong>
                    <span className="approval-gate-note" title={summary}>{summary}</span>
                    {total > 1 && <span className="approval-gate-count">1 / {total}</span>}
                </div>

                <dl className="approval-gate-details">
                    <div><dt>工具</dt><dd><code>{pending.name}</code></dd></div>
                    {approvalDetails.map((detail) => (
                        <div key={detail.label}>
                            <dt>{detail.label}</dt>
                            <dd>{detail.value}</dd>
                        </div>
                    ))}
                    <div>
                        <dt>触发原因</dt>
                        <dd>{pending.action === 'auto' ? '自动风险评估不确定，已升级人工确认' : '当前策略要求人工逐项确认'}</dd>
                    </div>
                </dl>

                {pending.aiRiskReason && (
                    <div className="approval-gate-risk-hint" role="note">
                        <Info size={13} strokeWidth={1.8} aria-hidden="true" />
                        <div>
                            <strong>AI 风险提示（仅供参考）</strong>
                            <p>{pending.aiRiskReason}</p>
                        </div>
                    </div>
                )}

                {customPreview ?? (
                    <pre className="instrument approval-gate-preview" aria-label="待执行冻结参数">
                        {formatRawJsonText(pending.input) || pending.input}
                    </pre>
                )}

                {errorMessage && (
                    <p className="approval-gate-error" role="alert">
                        <AlertCircle size={13} aria-hidden="true" />
                        <span>裁决失败：{errorMessage}</span>
                    </p>
                )}

                <div className="approval-gate-foot">
                    <span className="approval-gate-hint" role="status">
                        {resolving ? (
                            <>
                                <LoaderCircle className="is-spinning" size={13} aria-hidden="true" />
                                <span>正在提交裁决…</span>
                            </>
                        ) : '仅授权本次调用（冻结参数不可修改）'}
                    </span>
                    <button
                        className="approval-gate-deny"
                        type="button"
                        disabled={buttonsDisabled}
                        onClick={() => void ctx.decide(pending, false)}
                    >
                        <X size={13} aria-hidden="true" />
                        <span>拒绝</span>
                    </button>
                    <button
                        className="approval-gate-approve"
                        type="button"
                        disabled={buttonsDisabled}
                        onClick={() => void ctx.decide(pending, true)}
                    >
                        <Check size={13} aria-hidden="true" />
                        <span>批准执行</span>
                    </button>
                </div>
            </div>
        </section>
    )
}
