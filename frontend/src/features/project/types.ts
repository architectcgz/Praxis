import type { SubmitEvent } from 'react'
import type { AppError, InvalidProjectEntry, ProjectState, Session } from '../../api'

export type ProjectGroup = {
    id: string
    name: string
    path: string
    state: ProjectState
    createdAt: string
    updatedAt: string
    sessions: Session[]
}

export type ProjectPanelProps = {
    projectGroups: ProjectGroup[]
    invalidProjects: InvalidProjectEntry[]
    projectsLoading: boolean
    projectsLoaded: boolean
    projectsError: AppError | null
    sessionsCount: number
    selectedSessionID: string
    selectedProjectID: string
    activeProjectID: string
    closingSessionIds: ReadonlySet<string>
    deletingProjectIds: ReadonlySet<string>
    lookupID: string
    searchOpen: boolean
    collapsedProjects: Record<string, boolean>
    busy: boolean
    actionsDisabled: boolean
    onLookupChange: (value: string) => void
    onLoadSession: (event: SubmitEvent<HTMLFormElement>) => void
    onToggleSearch: () => void
    onRetryCatalog: () => void
    onOpenProject: () => void
    onEditProject: (project: ProjectGroup) => void
    onRequestDeleteProject: (project: ProjectGroup) => void
    onOpenSession: (project: ProjectGroup) => void
    onDeleteSession: (projectId: string, sessionId: string) => Promise<boolean>
    onRenameSession: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealSessionFile: (sessionId: string) => Promise<boolean>
    onSelectProject: (project: ProjectGroup) => void
    onSelectSession: (id: string) => void
    onToggleProject: (key: string) => void
    onCloseNavigation?: () => void
    onInnerModalChange?: (open: boolean) => void
}
