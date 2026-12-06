import { Call, CancelError, CancellablePromise } from '@wailsio/runtime'
import {
    AppError,
    failureToAppError,
    isRpcErrorCode,
    isRunErrorCode,
    isToolErrorCode,
    type Failure,
} from './errors'

function parseFailureRecord(raw: unknown): Failure | null {
    let candidate = raw
    if (typeof candidate === 'string') {
        const trimmed = candidate.trim()
        if (!trimmed.startsWith('{')) return null
        try {
            candidate = JSON.parse(trimmed)
        } catch {
            return null
        }
    }
    if (!candidate || typeof candidate !== 'object' || Array.isArray(candidate)) {
        return null
    }
    const record = candidate as Record<string, unknown>
    if (typeof record.code !== 'string' || !record.code.trim()) {
        return null
    }
    const rawParams = record.params
    const params = rawParams && typeof rawParams === 'object' && !Array.isArray(rawParams)
        ? rawParams as Record<string, unknown>
        : undefined
    return params
        ? { code: record.code.trim(), params }
        : { code: record.code.trim() }
}

function isBridgeUnavailableError(error: unknown): boolean {
    if (error instanceof ReferenceError) {
        return true
    }
    if (error instanceof TypeError) {
        const message = error.message.toLowerCase()
        return (
            message.includes('failed to fetch')
            || message.includes('networkerror')
            || message.includes('load failed')
            || message.includes('fetch')
            || message.includes('network')
            || message.includes('invalid url')
        )
    }
    return false
}

/**
 * 唯一 Wails 绑定入站错误归约入口：
 * - 从 RuntimeError.cause（或结构化 cause）提取受控 { code, params? } 转为 AppError；
 * - 将 ReferenceError 与明确的网络/桥接故障归一为 binding_unavailable；
 * - 其余未知异常统一归一为 generic.internal_error，绝不透传原始错误正文。
 */
export function normalizeBindingError(error: unknown): AppError {
    if (error instanceof AppError) {
        return error
    }
    if (error instanceof CancelError) {
        return new AppError('request_canceled')
    }
    if (error instanceof Call.RuntimeError) {
        const causeFailure = parseFailureRecord(error.cause)
        if (causeFailure) {
            return failureToAppError(causeFailure)
        }
        const codeCandidate = error.message.trim()
        if (isRpcErrorCode(codeCandidate) || isRunErrorCode(codeCandidate) || isToolErrorCode(codeCandidate)) {
            return failureToAppError({ code: codeCandidate })
        }
        return new AppError('generic.internal_error')
    }
    if (error && typeof error === 'object' && 'cause' in error) {
        const causeFailure = parseFailureRecord((error as { cause?: unknown }).cause)
        if (causeFailure) {
            return failureToAppError(causeFailure)
        }
    }
    if (isBridgeUnavailableError(error)) {
        return new AppError('binding_unavailable')
    }
    return new AppError('generic.internal_error')
}

/**
 * Wails 3 生成绑定唯一调用包装出口：
 * - 透传返回 CancellablePromise<T>，调用 .cancel() 时同步转发取消底层 Wails 请求（实时取消 Go 侧 ctx）；
 * - 将底层 reject 统一经 normalizeBindingError 归约为 AppError。
 */
export function callBinding<T>(call: () => CancellablePromise<T>): CancellablePromise<T> {
    let inner: CancellablePromise<T> | null = null
    let cancelled = false
    return new CancellablePromise<T>(
        (resolve, reject) => {
            try {
                inner = call()
            } catch (error) {
                reject(normalizeBindingError(error))
                return
            }
            void inner.then(
                (value) => {
                    if (!cancelled) {
                        resolve(value)
                    }
                },
                (error: unknown) => {
                    if (cancelled) {
                        return
                    }
                    reject(normalizeBindingError(error))
                },
            )
        },
        (cause) => {
            cancelled = true
            return inner?.cancel(cause)
        },
    )
}
