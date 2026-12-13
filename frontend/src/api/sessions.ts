import type { PageCursor } from '../../bindings/praxis/core'
import { SessionBindings } from '../../bindings/praxis/wails/bindings'
import { decodeEntry } from './agents'
import { callBinding } from './bindings'

export { ApprovalMode } from '../../bindings/praxis/core'
export type { Session } from '../../bindings/praxis/core'
export type OpenedSession = Awaited<ReturnType<typeof openSession>>
export type SessionApprovalState = OpenedSession['approval']

export function searchSessions(query: string, after?: PageCursor) {
    return callBinding(() => SessionBindings.SearchSessions(query, { limit: 100, after }))
}

export function openSession(projectId: string, sessionId: string) {
    return callBinding(
        () => SessionBindings.OpenSession(projectId, sessionId),
        (opened) => ({
            ...opened,
            agents: opened.agents ?? [],
            primaryHistory: {
                ...opened.primaryHistory,
                entries: (opened.primaryHistory.entries ?? []).map(decodeEntry),
            },
        }),
    )
}

export function closeSession(projectId: string, sessionId: string) {
    return callBinding(() => SessionBindings.CloseSession(projectId, sessionId))
}
