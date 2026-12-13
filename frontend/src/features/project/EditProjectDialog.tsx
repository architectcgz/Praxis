import { useId, useState, type SubmitEvent } from 'react'
import { ModalDialog } from '../../components/ui'
import type { Project, ProjectState, UpdateProjectRequest } from '../../api'
import { readableError } from '../../shared/errors'

export type EditProjectDialogProps = {
    project: Project
    openTabCount: number
    busy: boolean
    onSave: (projectId: string, req: UpdateProjectRequest) => Promise<Project>
    onClose: () => void
}

/**
 * 项目编辑弹窗：
 * - 仅允许更新名称与 active/archived 启停状态，已绑定本地目录路径严格只读；
 * - 存在未关闭关联页签时明确阻止归档并提示先关闭页签，但允许恢复启用（archived -> active）或修改名称。
 */
export function EditProjectDialog({
    project,
    openTabCount,
    busy,
    onSave,
    onClose,
}: EditProjectDialogProps) {
    const nameID = useId()
    const pathID = useId()
    const stateID = useId()
    const [name, setName] = useState(project.name)
    const [state, setState] = useState<ProjectState>(project.state)
    const [error, setError] = useState('')

    const wasArchived = project.state === 'archived'
    const archiveBlocked = !wasArchived && openTabCount > 0
    const tryingBlockedArchive = archiveBlocked && state === 'archived'
    const restoringWithOpenTabs = wasArchived && state === 'active' && openTabCount > 0

    const submit = async (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const trimmedName = name.trim()
        if (!trimmedName || busy) return
        if (tryingBlockedArchive) {
            setError(`该项目仍有 ${openTabCount} 个关联会话页签未关闭，请先关闭全部关联页签后再归档。`)
            return
        }
        setError('')
        try {
            // 已归档项目可以有只读页签，单纯改名不能再次提交归档请求。
            const change = state === project.state ? { name: trimmedName } : { name: trimmedName, state }
            await onSave(project.id, change)
            onClose()
        } catch (err) {
            setError(readableError(err))
        }
    }

    return (
        <ModalDialog
            category="项目管理"
            title="编辑项目"
            closeLabel="关闭编辑项目对话框"
            busy={busy}
            error={error}
            onClose={onClose}
        >
            <form className="project-form" onSubmit={(event) => void submit(event)}>
                <label htmlFor={nameID}>项目名称</label>
                <input
                    id={nameID}
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    autoComplete="off"
                    autoFocus
                    required
                    disabled={busy}
                />

                <label htmlFor={pathID}>项目目录（已绑定，不可修改）</label>
                <input
                    id={pathID}
                    value={project.path}
                    readOnly
                    aria-readonly="true"
                    className="input-readonly"
                />

                <label htmlFor={stateID}>项目状态</label>
                <select
                    id={stateID}
                    value={state}
                    onChange={(event) => {
                        setError('')
                        setState(event.target.value as ProjectState)
                    }}
                    disabled={busy}
                >
                    <option value="active">启用（active）— 允许新建会话、提交任务与修改审批</option>
                    <option value="archived" disabled={archiveBlocked}>
                        归档（archived）— 仅只读浏览历史，禁止新建会话与发送消息
                    </option>
                </select>

                {archiveBlocked && (
                    <p className="project-form-hint is-warn" role="note">
                        当前有 {openTabCount} 个关联会话页签仍处于打开状态。你可以修改项目名称，但归档前须先手动关闭全部关联页签。
                    </p>
                )}

                {restoringWithOpenTabs && (
                    <p className="project-form-hint is-info" role="note">
                        恢复启用后，已打开的 {openTabCount} 个只读会话页签将立即恢复可操作状态，无需关闭重开。
                    </p>
                )}

                <div className="modal-actions">
                    <button className="modal-secondary" type="button" onClick={onClose} disabled={busy}>
                        取消
                    </button>
                    <button
                        className="modal-primary"
                        type="submit"
                        disabled={busy || !name.trim() || tryingBlockedArchive}
                    >
                        {busy ? '保存中…' : '保存变更'}
                    </button>
                </div>
            </form>
        </ModalDialog>
    )
}
