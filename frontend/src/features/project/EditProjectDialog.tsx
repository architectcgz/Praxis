import { useId, useState, type SubmitEvent } from 'react'
import { ModalDialog } from '../../components/ui'
import type { Project, ProjectState, UpdateProjectRequest } from '../../api'
import { readableError } from '../../shared/errors'
import type { ProjectGroup } from './types'

export type EditProjectDialogProps = {
    project: ProjectGroup
    onSave: (projectId: string, req: UpdateProjectRequest) => Promise<Project>
    onClose: () => void
}

/** 项目编辑弹窗：仅允许更新名称与 active/archived 启停状态，已绑定本地目录路径严格只读不可修改。 */
export function EditProjectDialog({ project, onSave, onClose }: EditProjectDialogProps) {
    const nameID = useId()
    const pathID = useId()
    const stateID = useId()
    const [name, setName] = useState(project.name)
    const [state, setState] = useState<ProjectState>(project.state)
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState('')

    const submit = async (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const trimmedName = name.trim()
        if (!trimmedName || busy) return
        setBusy(true)
        setError('')
        try {
            await onSave(project.id, { name: trimmedName, state })
            onClose()
        } catch (err) {
            setError(readableError(err))
        } finally {
            setBusy(false)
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
                    onChange={(event) => setState(event.target.value as ProjectState)}
                    disabled={busy}
                >
                    <option value="active">启用（active）— 允许新建会话与执行工具</option>
                    <option value="archived">归档（archived）— 仅可只读回看历史，禁止新建会话</option>
                </select>

                <div className="modal-actions">
                    <button className="modal-secondary" type="button" onClick={onClose} disabled={busy}>
                        取消
                    </button>
                    <button
                        className="modal-primary"
                        type="submit"
                        disabled={busy || !name.trim()}
                    >
                        {busy ? '保存中…' : '保存变更'}
                    </button>
                </div>
            </form>
        </ModalDialog>
    )
}
