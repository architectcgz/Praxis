import { useCallback, useEffect, useRef, useState } from 'react'
import { AppError, compactSession, type ModelChoice } from '../../api'
import { toAppError } from '../../shared/errors'

export const WORKSPACE_COMMANDS = [
    { name: '/new', description: '在当前项目中新建会话' },
    { name: '/compact', description: '主动压缩当前会话上下文（可附关注点）' },
] as const

export type WorkspaceCommandOptions = {
    projectID: string
    sessionID: string
    modelChoice: ModelChoice | null
    createNewSession: (projectID: string) => Promise<boolean>
    setInput: (value: string) => void
}

function parseSlashCommand(raw: string): { name: string; arg: string } {
    const trimmed = raw.trim()
    const spaceIndex = trimmed.search(/\s/)
    if (spaceIndex < 0) {
        return { name: trimmed.toLowerCase(), arg: '' }
    }
    return {
        name: trimmed.slice(0, spaceIndex).toLowerCase(),
        arg: trimmed.slice(spaceIndex).trim(),
    }
}

/** 处理会话输入框快捷命令（/new 新建会话、/compact 主动压缩上下文）。 */
export function useWorkspaceCommands({
    projectID,
    sessionID,
    modelChoice,
    createNewSession,
    setInput,
}: WorkspaceCommandOptions) {
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState<AppError | null>(null)
    const [commandNotice, setCommandNotice] = useState('')
    const pendingRef = useRef(false)
    const generationRef = useRef(0)

    useEffect(() => {
        pendingRef.current = false
        setBusy(false)
        return () => {
            generationRef.current += 1
            pendingRef.current = false
        }
    }, [projectID, sessionID])

    const clearCommandNotice = useCallback(() => setCommandNotice(''), [])
    const clearError = useCallback(() => setError(null), [])

    const runCommand = useCallback(async (command: string): Promise<boolean> => {
        if (pendingRef.current) return false
        const { name, arg } = parseSlashCommand(command)
        if (!name) return false
        if (name !== '/new' && name !== '/compact') {
            setCommandNotice('')
            setError(new AppError('input.rejected', { message: `不支持的快捷命令：${name}` }))
            return false
        }
        if (name === '/new' && arg) {
            setCommandNotice('')
            setError(new AppError('input.rejected', { message: '/new 命令不接受额外参数。' }))
            return false
        }
        const compactModel = name === '/compact' && modelChoice?.providerId && modelChoice.modelId
            ? modelChoice
            : null
        if (name === '/compact' && !compactModel) {
            setCommandNotice('')
            setError(new AppError('model.not_configured'))
            return false
        }

        pendingRef.current = true
        const request = ++generationRef.current
        setBusy(true)
        setError(null)
        setCommandNotice('')
        try {
            if (compactModel) {
                const result = await compactSession({
                    projectId: projectID,
                    sessionId: sessionID,
                    model: compactModel,
                    focus: arg || undefined,
                })
                if (generationRef.current === request) {
                    setInput('')
                    setCommandNotice(
                        result.changed
                            ? `上下文已压缩（约 ${result.beforeTokens.toLocaleString()} -> ${result.afterTokens.toLocaleString()} tokens）`
                            : '当前会话暂无可压缩的新对话内容',
                    )
                }
                return true
            }
            const created = await createNewSession(projectID)
            if (created && generationRef.current === request) {
                setInput('')
                setCommandNotice('已在当前项目中新建会话')
            }
            return created
        } catch (reason) {
            if (generationRef.current === request) {
                setError(toAppError(reason))
            }
            return false
        } finally {
            if (generationRef.current === request) {
                pendingRef.current = false
                setBusy(false)
            }
        }
    }, [createNewSession, modelChoice, projectID, sessionID, setInput])

    return { busy, error, clearError, runCommand, commandNotice, clearCommandNotice }
}
