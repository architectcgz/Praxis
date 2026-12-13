import type { ApprovalMode, PageCursor } from '../../bindings/praxis/core'
import type { CreateProjectRequest, UpdateProjectRequest } from '../../bindings/praxis/sdk'
import { ProjectBindings } from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

export { ProjectState } from '../../bindings/praxis/core'
export type { Project, PageCursor, InvalidProject as InvalidProjectEntry } from '../../bindings/praxis/core'
export type { CreateProjectRequest, UpdateProjectRequest } from '../../bindings/praxis/sdk'

export function listProjects(after?: PageCursor) {
    return callBinding(() => ProjectBindings.ListProjects({ limit: 100, after }))
}

export function createProject(req: CreateProjectRequest) {
    return callBinding(() => ProjectBindings.CreateProject(req))
}

export function getProject(projectId: string) {
    return callBinding(() => ProjectBindings.GetProject(projectId))
}

export function updateProject(projectId: string, req: UpdateProjectRequest) {
    return callBinding(() => ProjectBindings.UpdateProject(projectId, req))
}

export function deleteProject(projectId: string) {
    return callBinding(() => ProjectBindings.DeleteProject(projectId))
}

export function pickProjectDirectory() {
    return callBinding(() => ProjectBindings.PickProjectDirectory())
}

export function createSession(projectId: string, title = '') {
    return callBinding(() => ProjectBindings.CreateSession(projectId, title))
}

export function listSessions(projectId: string, after?: PageCursor) {
    return callBinding(() => ProjectBindings.ListSessions(projectId, { limit: 100, after }))
}

export function renameSession(projectId: string, sessionId: string, expectedTitle: string, title: string) {
    return callBinding(() => ProjectBindings.RenameSession(projectId, sessionId, expectedTitle, title))
}

export function setSessionApprovalMode(projectId: string, sessionId: string, mode: ApprovalMode | null) {
    return callBinding(() => ProjectBindings.SetSessionApprovalMode(projectId, sessionId, mode))
}

export function deleteSession(projectId: string, sessionId: string) {
    return callBinding(() => ProjectBindings.DeleteSession(projectId, sessionId))
}
