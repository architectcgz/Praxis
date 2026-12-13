import type { Project } from '../../api'

export type PartitionedProjects = {
    active: Project[]
    archived: Project[]
}

/** 按项目状态拆分启用项目与归档区，严格保留后端 updated_at DESC, id ASC 排序。 */
export function partitionProjects(projects: readonly Project[]): PartitionedProjects {
    const active: Project[] = []
    const archived: Project[] = []
    for (const project of projects) {
        if (project.state === 'archived') {
            archived.push(project)
        } else {
            active.push(project)
        }
    }
    return { active, archived }
}

/** 在已加载项目页中按名称、路径或 ID 筛选匹配项，供跨项目搜索区快速进入项目概览。 */
export function filterProjects(projects: readonly Project[], query: string): Project[] {
    const normalized = query.trim().toLowerCase()
    if (!normalized) return []
    return projects.filter((project) => (
        project.name.toLowerCase().includes(normalized)
        || project.path.toLowerCase().includes(normalized)
        || project.id.toLowerCase().includes(normalized)
    ))
}
