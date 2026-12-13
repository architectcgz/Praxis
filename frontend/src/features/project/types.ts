import type { SubmitEvent } from 'react'
import type { AppError, InvalidProjectEntry, Project, Session } from '../../api'

export type ProjectPanelProps = {
    projects: Project[]
    projectsById: ReadonlyMap<string, Project>
    invalidProjects: InvalidProjectEntry[]
    projectsLoading: boolean
    projectsLoaded: boolean
    projectsHasMore: boolean
    projectsLoadingMore: boolean
    projectsError: AppError | null
    sessionsCount: number
    selectedSessionID: string
    selectedProjectID: string
    activeProjectID: string
    closingSessionIds: ReadonlySet<string>
    deletingSessionIds: ReadonlySet<string>
    deletingProjectIds: ReadonlySet<string>
    updatingProjectIds: ReadonlySet<string>
    lookupID: string
    searchOpen: boolean
    searchSessions: Session[]
    searchLoading: boolean
    searchLoaded: boolean
    searchHasMore: boolean
    searchLoadingMore: boolean
    searchError: AppError | null
    collapsedProjects: Record<string, boolean>
    archivedOpen: boolean
    busy: boolean
    actionsDisabled: boolean
    onLookupChange: (value: string) => void
    onLoadSession: (event: SubmitEvent<HTMLFormElement>) => void
    onToggleSearch: () => void
    onRetryCatalog: () => void
    onLoadMoreProjects: () => void
    onLoadMoreSearch: () => void
    onRetrySearch: () => void
    onOpenProject: () => void
    onOpenSession: (project: Project) => void
    onDeleteSession: (projectId: string, sessionId: string) => Promise<boolean>
    onRenameSession: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealSessionFile: (projectId: string, sessionId: string) => Promise<boolean>
    onSelectProject: (project: Project) => void
    onSelectSession: (projectId: string, sessionId: string, title?: string) => void
    onToggleProject: (projectId: string, nextCollapsed: boolean) => void
    onToggleArchived: () => void
    onCloseNavigation?: () => void
    onInnerModalChange?: (open: boolean) => void
}
