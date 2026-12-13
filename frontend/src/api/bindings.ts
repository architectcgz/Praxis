import { Call, CancelError, CancellablePromise } from '@wailsio/runtime'
import {
    AppError,
    failureToAppError,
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

/** 查询被替换或页签销毁时同时取消 Wails 请求；写操作不绑定视图生命周期。 */
export async function withSignal<T>(signal: AbortSignal, request: CancellablePromise<T>): Promise<T> {
    const cancel = () => { void request.cancel() }
    if (signal.aborted) cancel()
    else signal.addEventListener('abort', cancel, { once: true })
    try {
        return await request
    } finally {
        signal.removeEventListener('abort', cancel)
    }
}

/**
 * 唯一 Wails 绑定入站错误归约入口：
 * - 从 RuntimeError.cause（或结构化 cause）提取受控 { code, params? } 转为 AppError；
 * - 将桥接引用缺失归一为 binding_unavailable；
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
        return new AppError('generic.internal_error')
    }
    if (error && typeof error === 'object' && 'cause' in error) {
        const causeFailure = parseFailureRecord((error as { cause?: unknown }).cause)
        if (causeFailure) {
            return failureToAppError(causeFailure)
        }
    }
    if (error instanceof ReferenceError) {
        return new AppError('binding_unavailable')
    }
    return new AppError('generic.internal_error')
}

/**
 * Wails 3 生成绑定唯一调用包装出口：
 * - 透传返回 CancellablePromise<R>，调用 .cancel() 时同步转发取消底层 Wails 请求（实时取消 Go 侧 ctx）；
 * - 将底层 reject 与可选解码变换异常统一经 normalizeBindingError 归约为 AppError。
 */
export function callBinding<T>(call: () => CancellablePromise<T>): CancellablePromise<T>
export function callBinding<T, R>(
    call: () => CancellablePromise<T>,
    transform: (value: T) => R,
): CancellablePromise<R>
export function callBinding<T, R = T>(
    call: () => CancellablePromise<T>,
    transform?: (value: T) => R,
): CancellablePromise<R> {
    let inner: CancellablePromise<T> | null = null
    let cancelled = false
    return new CancellablePromise<R>(
        (resolve, reject) => {
            try {
                inner = call()
            } catch (error) {
                reject(normalizeBindingError(error))
                return
            }
            void inner.then(
                (value) => {
                    if (cancelled) {
                        return
                    }
                    try {
                        resolve(transform ? transform(value) : (value as unknown as R))
                    } catch (error) {
                        reject(normalizeBindingError(error))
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
