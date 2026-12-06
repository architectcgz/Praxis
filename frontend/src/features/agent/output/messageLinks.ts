import { openExternalURL, revealPath } from '../../../api'

export type MessageLink =
    | { kind: 'path'; path: string }
    | { kind: 'external'; url: string }
    | { kind: 'blocked' }

/** 解析 Markdown 链接：仅放行 http/https 外部链接或安全项目路径，拦截危险协议与控制字符。 */
export function parseMessageLink(href: string, basePath = ''): MessageLink {
    const value = href.trim()
    if (!value || value.startsWith('#') || /[\u0000-\u001f\u007f]/.test(value)) {
        return { kind: 'blocked' }
    }
    try {
        if (/^https?:\/\//i.test(value) || value.startsWith('//')) {
            const url = new URL(value.startsWith('//') ? `https:${value}` : value)
            if (!url.host) return { kind: 'blocked' }
            return { kind: 'external', url: url.href }
        }
        // 严禁 file://、javascript:、data:、vbscript: 等协议直接触发。
        if (/^[a-z][a-z\d+.-]*:/i.test(value) && !/^[a-z]:[\\/]/i.test(value)) {
            return { kind: 'blocked' }
        }
        let path = decodeURIComponent(value.split(/[?#]/, 1)[0])
        if (!path || /[\u0000-\u001f\u007f]/.test(path) || /^[\\/]{2}/.test(path)) {
            return { kind: 'blocked' }
        }
        path = path.replace(/\\/g, '/')
        if (basePath && !path.startsWith('/') && !/^[a-z]:\//i.test(path)) {
            path = basePath.slice(0, basePath.lastIndexOf('/') + 1) + path
        }
        return { kind: 'path', path }
    } catch {
        return { kind: 'blocked' }
    }
}

/** 安全分派消息正文链接：外部链接走 openExternalURL，项目内路径走 revealPath(sessionId, path)。 */
export async function handleMessageLink(
    href: string,
    kind: 'external' | 'path',
    sessionId?: string,
): Promise<void> {
    if (kind === 'external') {
        await openExternalURL(href)
        return
    }
    if (sessionId) {
        await revealPath(sessionId, href)
    }
}
