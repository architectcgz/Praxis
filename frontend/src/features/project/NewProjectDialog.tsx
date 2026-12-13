import { useId, useState, type SubmitEvent } from 'react'
import { useMutation } from '@tanstack/react-query'
import { FolderOpen } from 'lucide-react'
import { ModalDialog } from '../../components/ui'
import {
    pickProjectDirectory,
    type CreateProjectRequest,
    type Project,
} from '../../api'
import { readableError } from '../../shared/errors'

export type NewProjectDialogProps = {
    creating: boolean
    onCreate: (req: CreateProjectRequest) => Promise<Project>
    onCreated: (project: Project) => void
    onClose: () => void
}

/** 本地项目注册弹窗：支持原生目录选择或手填路径，失败（如重复路径或无效目录）保留表单内容并高亮原因。 */
export function NewProjectDialog({ creating, onCreate, onCreated, onClose }: NewProjectDialogProps) {
    const nameID = useId()
    const pathID = useId()
    const [projectName, setProjectName] = useState('')
    const [projectPath, setProjectPath] = useState('')
    const [error, setError] = useState('')

    const pickMutation = useMutation({
        mutationFn: () => pickProjectDirectory(),
    })

    const busy = pickMutation.isPending || creating

    const chooseProjectPath = async () => {
        if (busy) return
        setError('')
        try {
            const selectedPath = await pickMutation.mutateAsync()
            if (selectedPath) {
                setProjectPath(selectedPath)
                if (!projectName.trim()) {
                    const folderName = selectedPath.replace(/[\\/]+$/, '').split(/[\\/]/).pop()
                    if (folderName) setProjectName(folderName)
                }
            }
        } catch (err) {
            setError(readableError(err))
        }
    }

    const submit = async (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const name = projectName.trim()
        const path = projectPath.trim()
        if (!name || !path || busy) return
        setError('')
        try {
            const created = await onCreate({ name, path })
            onCreated(created)
            onClose()
        } catch (err) {
            setError(readableError(err))
        }
    }

    return (
        <ModalDialog
            category="项目管理"
            title="注册本地项目"
            closeLabel="关闭注册项目对话框"
            busy={busy}
            error={error}
            onClose={onClose}
        >
            <form className="project-form" onSubmit={(event) => void submit(event)}>
                <label htmlFor={nameID}>项目名称</label>
                <input
                    id={nameID}
                    value={projectName}
                    onChange={(event) => setProjectName(event.target.value)}
                    placeholder="例如：Praxis"
                    autoComplete="off"
                    autoFocus
                    required
                    disabled={busy}
                />
                <label htmlFor={pathID}>本地项目目录路径</label>
                <div className="project-path-control">
                    <input
                        id={pathID}
                        value={projectPath}
                        onChange={(event) => setProjectPath(event.target.value)}
                        placeholder="例如：E:\Projects\my-project"
                        autoComplete="off"
                        required
                        disabled={busy}
                    />
                    <button
                        className="path-picker-button"
                        type="button"
                        title="打开系统目录选择器"
                        onClick={() => void chooseProjectPath()}
                        disabled={busy}
                    >
                        <FolderOpen size={16} strokeWidth={1.8} aria-hidden="true" />
                        <span>选择目录</span>
                    </button>
                </div>
                <div className="modal-actions">
                    <button className="modal-secondary" type="button" onClick={onClose} disabled={busy}>
                        取消
                    </button>
                    <button
                        className="modal-primary"
                        type="submit"
                        disabled={busy || !projectName.trim() || !projectPath.trim()}
                    >
                        {creating ? '注册中…' : '创建项目'}
                    </button>
                </div>
            </form>
        </ModalDialog>
    )
}
