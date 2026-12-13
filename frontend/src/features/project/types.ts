import type { SubmitEvent } from 'react'
import type { AppError, InvalidProjectEntry, Project, Session } from '../../api'

/** 分页会话列表状态与续页/重试操作（项目概览与跨项目搜索共用）。 */
export type PaginatedSessionList = {
    items: readonly Session[]
    loading: boolean
    loaded: boolean
    hasMore: boolean
    loadingMore: boolean
    error: AppError | null
    onLoadMore: () => void
    onRetry: () => void
}

/** 项目目录分页状态、项目索引、异常项目记录及项目级变更中集合。 */
export type ProjectCatalogSection = {
    items: readonly Project[]
    byId: ReadonlyMap<string, Project>
    invalid: readonly InvalidProjectEntry[]
    loading: boolean
    loaded: boolean
    hasMore: boolean
    loadingMore: boolean
    error: AppError | null
    deletingIds: ReadonlySet<string>
    updatingIds: ReadonlySet<string>
    onLoadMore: () => void
    onRetry: () => void
}

/** 跨项目会话与项目检索状态及分页结果。 */
export type ProjectSearchSection = PaginatedSessionList & {
    open: boolean
    query: string
    onToggle: () => void
    onQueryChange: (value: string) => void
    onSubmit: (event: SubmitEvent<HTMLFormElement>) => void
}

/** 目录面板当前选中的项目、会话及活动会话所属项目。 */
export type ProjectPanelSelection = {
    sessionId: string
    projectId: string
    activeProjectId: string
}

/** 目录面板折叠展开、归档区开关与窄窗抽屉内弹窗联动状态。 */
export type ProjectPanelDisplay = {
    collapsedProjects: Readonly<Record<string, boolean>>
    archivedOpen: boolean
    onToggleProject: (projectId: string, nextCollapsed: boolean) => void
    onToggleArchived: () => void
    onCloseNavigation?: () => void
    onInnerModalChange?: (open: boolean) => void
}

/** 目录面板内的项目级操作入口。 */
export type ProjectPanelProjectActions = {
    onCreate: () => void
    onSelect: (project: Project) => void
    onCreateSession: (project: Project) => void
}

/** 目录面板内的会话级操作入口与进行中状态。 */
export type ProjectPanelSessionActions = {
    closingIds: ReadonlySet<string>
    deletingIds: ReadonlySet<string>
    onSelect: (projectId: string, sessionId: string, title?: string) => void
    onDelete: (projectId: string, sessionId: string) => Promise<boolean>
    onRename: (projectId: string, sessionId: string, expectedTitle: string, nextTitle: string) => Promise<boolean>
    onRevealFile: (projectId: string, sessionId: string) => Promise<boolean>
}

export type ProjectPanelProps = {
    projects: ProjectCatalogSection
    search: ProjectSearchSection
    selection: ProjectPanelSelection
    display: ProjectPanelDisplay
    projectActions: ProjectPanelProjectActions
    sessionActions: ProjectPanelSessionActions
    busy: boolean
    actionsDisabled: boolean
}
