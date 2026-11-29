import { getSessionBinding } from './bindings'
import type { SessionSnapshot as GeneratedSessionSnapshot } from '../../bindings/praxis/wails/bindings'
import type { HistoryPage } from './agents'
import { parseToolApproval, type RawToolApproval, type ToolApproval } from './commands'

export type SessionSnapshot = Omit<
    GeneratedSessionSnapshot,
    'history' | 'approvalMode' | 'pendingApprovals'
> & {
    history: HistoryPage
    approvalMode: SessionApprovalMode
    pendingApprovals: ToolApproval[]
}

export type SessionSummary = {
    id: string
    projectId: string
    title: string
    createdAt: string
    updatedAt: string
}

export type CreateSessionRequest = { sessionId: string; projectId: string }
export type ApprovalMode = 'ask' | 'auto' | 'yolo'
export type SessionApprovalMode = {
    sessionId: string
    globalMode: ApprovalMode
    sessionMode: ApprovalMode | null
    effectiveMode: ApprovalMode
}

export async function listSessions(projectID: string) {
    return await getSessionBinding().ListSessions(projectID) ?? []
}

export function createSession(request: CreateSessionRequest) { return getSessionBinding().CreateSession(request) }

/** 保存并立即应用会话覆盖；null 恢复继承全局默认值。 */
export function setSessionApprovalMode(sessionId: string, mode: ApprovalMode | null) {
    return getSessionBinding().SetSessionApprovalMode({ sessionId, mode }) as Promise<SessionApprovalMode>
}

/** 后端快照返回首屏历史、审批模式和挂起审批。 */
export async function selectSession(sessionID: string): Promise<SessionSnapshot> {
    const raw = await getSessionBinding().SelectSession(sessionID) as unknown as Omit<
        SessionSnapshot,
        'pendingApprovals'
    > & {
        pendingApprovals?: RawToolApproval[]
    }
    return {
        ...raw,
        pendingApprovals: (raw.pendingApprovals ?? []).map(parseToolApproval),
    }
}

export function closeSession(sessionID: string) { return getSessionBinding().CloseSession(sessionID) }
export function deleteSession(sessionID: string) { return getSessionBinding().DeleteSession(sessionID) }
export function renameSession(sessionID: string, title: string) { return getSessionBinding().RenameSession(sessionID, title) }

/** 在系统文件管理器中定位指定 Session 的 JSONL 文件；失败时拒绝 Promise。 */
export function revealSessionFile(sessionID: string) { return getSessionBinding().RevealSessionFile(sessionID) }
