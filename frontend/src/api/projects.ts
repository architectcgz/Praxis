import type { CancellablePromise } from '@wailsio/runtime'
import type { Project, Session } from '../../bindings/praxis/core'
import {
    ProjectBindings,
    type CreateProjectRequest,
    type ProjectList,
    type UpdateProjectRequest,
    type UpdateSessionRequest,
} from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

export type { Project, ProjectState } from '../../bindings/praxis/core'
export type {
    CreateProjectRequest,
    InvalidProjectEntry,
    ProjectList,
    UpdateProjectRequest,
    UpdateSessionRequest,
} from '../../bindings/praxis/wails/bindings'

const DEFAULT_LIST_LIMIT = 200

export function listProjects(limit = DEFAULT_LIST_LIMIT): CancellablePromise<ProjectList> {
    return callBinding(() => ProjectBindings.ListProjects(limit)).then((result) => ({
        projects: result.projects ?? [],
        invalid: result.invalid ?? [],
    }))
}

export function createProject(req: CreateProjectRequest): CancellablePromise<Project> {
    return callBinding(() => ProjectBindings.CreateProject(req))
}

export function getProject(projectId: string): CancellablePromise<Project> {
    return callBinding(() => ProjectBindings.GetProject(projectId))
}

export function updateProject(projectId: string, req: UpdateProjectRequest): CancellablePromise<Project> {
    return callBinding(() => ProjectBindings.UpdateProject(projectId, req))
}

export function deleteProject(projectId: string): CancellablePromise<void> {
    return callBinding(() => ProjectBindings.DeleteProject(projectId))
}

export function pickProjectDirectory(): CancellablePromise<string> {
    return callBinding(() => ProjectBindings.PickProjectDirectory()).then((path) => path ?? '')
}

export function createSession(projectId: string, title = ''): CancellablePromise<Session> {
    return callBinding(() => ProjectBindings.CreateSession(projectId, title))
}

export function listSessions(projectId: string, limit = DEFAULT_LIST_LIMIT): CancellablePromise<Session[]> {
    return callBinding(() => ProjectBindings.ListSessions(projectId, limit)).then((sessions) => sessions ?? [])
}

export function updateSession(projectId: string, sessionId: string, req: UpdateSessionRequest): CancellablePromise<Session> {
    return callBinding(() => ProjectBindings.UpdateSession(projectId, sessionId, req))
}

export function deleteSession(projectId: string, sessionId: string): CancellablePromise<void> {
    return callBinding(() => ProjectBindings.DeleteSession(projectId, sessionId))
}
