import { useCallback, useEffect, useRef, useState } from 'react'
import { API_ERROR_CODES, startRun, type ApiErrorCode, type ModelSelection } from '../../api'
import { apiErrorCode, readableError } from '../../shared/errors'

type Options = {
    sessionID: string
    input: string
    modelSelection: ModelSelection
    mainActive: boolean
    setInput: (value: string) => void
}

/** 请求身份按会话、正文和模型选择复用，失败重试不改变同一输入的提交身份。 */
export function useRunSubmission({ sessionID, input, modelSelection, mainActive, setInput }: Options) {
    const [busy, setBusy] = useState(false)
    const [error, setError] = useState('')
    const [errorCode, setErrorCode] = useState<ApiErrorCode | undefined>()
    const pending = useRef(false)
    const generation = useRef(0)
    const submission = useRef<{ key: string; id: string } | null>(null)
    useEffect(() => () => { generation.current += 1 }, [])

    const submitRun = useCallback(async () => {
        if (!input.trim() || mainActive || pending.current) return false
        if (!modelSelection.providerId || !modelSelection.modelId) {
            setError('请先选择 Provider 和模型；没有可用模型时，请打开设置检查本地配置。')
            setErrorCode(API_ERROR_CODES.modelNotConfigured)
            return false
        }
        pending.current = true
        const request = ++generation.current
        setBusy(true)
        setError('')
        setErrorCode(undefined)
        try {
            const key = JSON.stringify([sessionID, input, modelSelection.providerId, modelSelection.modelId, modelSelection.reasoningLevel])
            if (submission.current?.key !== key) submission.current = { key, id: crypto.randomUUID() }
            await startRun({ sessionId: sessionID, submissionId: submission.current.id, prompt: input, ...modelSelection })
            if (request !== generation.current) return false
            submission.current = null
            setInput('')
            return true
        } catch (reason) {
            if (request === generation.current) {
                setError(readableError(reason))
                setErrorCode(apiErrorCode(reason))
            }
            return false
        } finally {
            pending.current = false
            if (request === generation.current) setBusy(false)
        }
    }, [input, mainActive, modelSelection, sessionID, setInput])

    const clearError = useCallback(() => { setError(''); setErrorCode(undefined) }, [])
    return { busy, error, errorCode, clearError, submitRun }
}
