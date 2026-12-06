import { useId, useState, type SubmitEvent } from 'react'
import { FolderOpen } from 'lucide-react'
import { ModalDialog } from '../../components/ui'
import { createProject, pickProjectDirectory, type Project } from '../../api'
import { readableError } from '../../shared/errors'

export type NewProjectDialogProps = {
    onCreated: (project: Project) => void
    onClose: () => void
}

/** 本地项目注册弹窗：支持原生目录选择或手填路径，失败（如重复路径或无效目录）保留表单内容并高亮原因。 */
export function NewProjectDialog({ onCreated, onClose }: NewProjectDialogProps) {
    const nameID = useId()
    const pathID = useId()
    const [projectName, setProjectName] = useState('')
    const [projectPath, setProjectPath] = useState('')
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState('')

    const chooseProjectPath = async () => {
        if (busy) return
        setBusy(true)
        setError('')
        try {
            const selectedPath = await pickProjectDirectory()
            if (selectedPath) {
                setProjectPath(selectedPath)
                if (!projectName.trim()) {
                    const folderName = selectedPath.replace(/[\\/]+$/, '').split(/[\\/]/).pop()
                    if (folderName) setProjectName(folderName)
                }
            }
        } catch (err) {
            setError(readableError(err))
        } finally {
            setBusy(false)
        }
    }

    const submit = async (event: SubmitEvent<HTMLFormElement>) => {
        event.preventDefault()
        const name = projectName.trim()
        const path = projectPath.trim()
        if (!name || !path || busy) return
        setBusy(true)
        setError('')
        try {
            const created = await createProject({ name, path })
            onCreated(created)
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
                        {busy ? '注册中…' : '创建项目'}
                    </button>
                </div>
            </form>
        </ModalDialog>
    )
}
