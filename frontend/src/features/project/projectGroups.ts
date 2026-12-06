import type { Project, Session } from '../../api'
import type { ProjectGroup } from './types'

function parseTime(value: string): number {
    const parsed = Date.parse(value)
    return Number.isNaN(parsed) ? 0 : parsed
}

/** 纯函数：按项目最近活跃时间倒序分组会话，支持关键字筛选与会话 ID 精确匹配。 */
export function buildProjectGroups(
    projects: readonly Project[],
    sessions: readonly Session[],
    query = '',
): ProjectGroup[] {
    const groups = new Map<string, ProjectGroup>()
    const sortedProjects = Array.from(projects).sort((a, b) => parseTime(b.updatedAt) - parseTime(a.updatedAt))

    for (const project of sortedProjects) {
        groups.set(project.id, {
            id: project.id,
            name: project.name,
            path: project.path,
            state: project.state,
            createdAt: project.createdAt,
            updatedAt: project.updatedAt,
            sessions: [],
        })
    }

    const sortedSessions = Array.from(sessions).sort((a, b) => parseTime(b.updatedAt) - parseTime(a.updatedAt))
    for (const session of sortedSessions) {
        const group = groups.get(session.projectId)
        if (group) {
            group.sessions.push(session)
        }
    }

    const allGroups = Array.from(groups.values())
    const normalized = query.trim().toLowerCase()
    if (!normalized) {
        return allGroups
    }

    return allGroups.flatMap((group) => {
        const projectMatches = group.name.toLowerCase().includes(normalized)
            || group.path.toLowerCase().includes(normalized)
            || group.id.toLowerCase().includes(normalized)
        const matchedSessions = group.sessions.filter((session) => (
            (session.title || '未命名会话').toLowerCase().includes(normalized)
            || session.id.toLowerCase().includes(normalized)
        ))
        if (matchedSessions.length > 0) {
            return [{
                id: group.id,
                name: group.name,
                path: group.path,
                state: group.state,
                createdAt: group.createdAt,
                updatedAt: group.updatedAt,
                sessions: matchedSessions,
            }]
        }
        if (projectMatches) {
            return [group]
        }
        return []
    })
}
