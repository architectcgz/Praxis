const SIDEBAR_OPEN_KEY = 'praxis.sidebar-open'

export type SessionViewPreference = {
    sidebarOpen: boolean
}

/** 读取轻量本地视图偏好（仅保存侧栏展开态，重启后不强制恢复上次全部已打开页签）。 */
export function readSessionViewPreference(): SessionViewPreference {
    try {
        const raw = window.localStorage.getItem(SIDEBAR_OPEN_KEY)
        if (raw === '0') return { sidebarOpen: false }
        if (raw === '1') return { sidebarOpen: true }
    } catch {
        // 忽略存储读取异常。
    }
    return { sidebarOpen: window.innerWidth > 860 }
}

export function writeSessionViewPreference(pref: SessionViewPreference): void {
    try {
        window.localStorage.setItem(SIDEBAR_OPEN_KEY, pref.sidebarOpen ? '1' : '0')
    } catch {
        // 忽略存储写入异常。
    }
}
