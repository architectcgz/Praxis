import type { CancellablePromise } from '@wailsio/runtime'
import { SystemBindings } from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

/** 在系统文件管理器中定位指定会话的主日志文件。 */
export function revealSessionMainLog(projectId: string, sessionId: string): CancellablePromise<void> {
    return callBinding(() => SystemBindings.RevealSessionMainLog(projectId, sessionId))
}

/** 在系统文件管理器中定位经后端核验归属当前会话项目目录或私有输出目录的文件路径。 */
export function revealPath(projectId: string, sessionId: string, path: string): CancellablePromise<void> {
    return callBinding(() => SystemBindings.RevealPath(projectId, sessionId, path))
}

/** 经后端权威协议核验后交由系统默认浏览器打开外部链接。 */
export function openExternalURL(rawUrl: string): CancellablePromise<void> {
    return callBinding(() => SystemBindings.OpenExternalURL(rawUrl))
}
