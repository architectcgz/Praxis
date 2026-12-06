import type { CancellablePromise } from '@wailsio/runtime'
import type { Session } from '../../bindings/praxis/core'
import {
    SessionBindings,
    type OpenedSession,
} from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

export type { ApprovalMode, Session } from '../../bindings/praxis/core'
export type { OpenedSession, SessionApprovalState } from '../../bindings/praxis/wails/bindings'

const DEFAULT_SEARCH_LIMIT = 200

export function searchSessions(query: string, limit = DEFAULT_SEARCH_LIMIT): CancellablePromise<Session[]> {
    return callBinding(() => SessionBindings.SearchSessions(query, limit)).then((sessions) => sessions ?? [])
}

export function openSession(sessionId: string): CancellablePromise<OpenedSession> {
    return callBinding(() => SessionBindings.OpenSession(sessionId)).then((opened) => ({
        session: opened.session,
        primaryAgentId: opened.primaryAgentId,
        agents: opened.agents ?? [],
        primaryHistory: {
            entries: opened.primaryHistory?.entries ?? [],
            hasMore: Boolean(opened.primaryHistory?.hasMore),
            nextCursor: opened.primaryHistory?.nextCursor ?? null,
        },
        approval: opened.approval,
        pendingApprovals: opened.pendingApprovals ?? [],
    }))
}

export function closeSession(sessionId: string): CancellablePromise<void> {
    return callBinding(() => SessionBindings.CloseSession(sessionId))
}
