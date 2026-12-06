import { useCallback, useEffect, useRef, useState } from 'react'
import { readableError } from '../../shared/errors'

export const WORKSPACE_COMMANDS = [
    { name: '/new', description: '在当前项目中新建会话' },
] as const

export type WorkspaceCommandOptions = {
    projectID: string
    createNewSession: (projectID: string) => Promise<boolean>
    setInput: (value: string) => void
}

/** 处理会话输入框快捷命令（仅保留真实能力 /new，无运行期配置热重载）。 */
export function useWorkspaceCommands({ projectID, createNewSession, setInput }: WorkspaceCommandOptions) {
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState('')
    const [commandNotice, setCommandNotice] = useState('')
    const pendingRef = useRef(false)
    const generationRef = useRef(0)

    useEffect(() => () => {
        generationRef.current += 1
    }, [])

    const clearCommandNotice = useCallback(() => setCommandNotice(''), [])
    const clearError = useCallback(() => setError(''), [])

    const runCommand = useCallback(async (command: string): Promise<boolean> => {
        if (pendingRef.current) return false
        const normalized = command.trim()
        if (!WORKSPACE_COMMANDS.some((item) => item.name === normalized)) {
            setError(`不支持的快捷命令：${normalized}`)
            return false
        }
        pendingRef.current = true
        const request = ++generationRef.current
        setBusy(true)
        setError('')
        setCommandNotice('')
        try {
            if (normalized === '/new') {
                if (!projectID) {
                    setError('当前会话未关联可新建会话的项目。')
                    return false
                }
                const created = await createNewSession(projectID)
                if (created && generationRef.current === request) {
                    setInput('')
                    setCommandNotice('已在当前项目中新建会话')
                }
                return created
            }
            return false
        } catch (reason) {
            if (generationRef.current === request) {
                setError(readableError(reason))
            }
            return false
        } finally {
            pendingRef.current = false
            if (generationRef.current === request) {
                setBusy(false)
            }
        }
    }, [createNewSession, projectID, setInput])

    return { busy, error, clearError, runCommand, commandNotice, clearCommandNotice }
}
