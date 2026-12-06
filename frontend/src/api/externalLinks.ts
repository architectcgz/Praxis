import { CancellablePromise } from '@wailsio/runtime'
import { SystemBindings } from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'
import { AppError } from './errors'

/** 前置校验 http/https 协议后经 SystemBindings.OpenExternalURL 交由系统浏览器安全打开。 */
export function openExternalURL(rawUrl: string): CancellablePromise<void> {
    const trimmed = rawUrl.trim()
    let parsed: URL
    try {
        parsed = new URL(trimmed)
    } catch {
        return CancellablePromise.reject(new AppError('invalid_request', { field: 'url' }))
    }
    if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.host) {
        return CancellablePromise.reject(new AppError('invalid_request', { field: 'url' }))
    }
    return callBinding(() => SystemBindings.OpenExternalURL(parsed.href))
}
