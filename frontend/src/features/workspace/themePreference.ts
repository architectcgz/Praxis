const THEME_PREFERENCE_KEY = 'praxis.color-theme'

export type ColorTheme = 'light' | 'dark'
export type ThemePreference = 'light' | 'dark' | 'system'

export function readThemePreference(): ThemePreference {
    try {
        const value = window.localStorage.getItem(THEME_PREFERENCE_KEY)
        if (value === 'light' || value === 'dark' || value === 'system') {
            return value
        }
    } catch {
        // 受限 webview 或隐私模式下忽略存储异常。
    }
    return 'system'
}

export function writeThemePreference(preference: ThemePreference): void {
    try {
        if (preference === 'system') {
            window.localStorage.removeItem(THEME_PREFERENCE_KEY)
        } else {
            window.localStorage.setItem(THEME_PREFERENCE_KEY, preference)
        }
    } catch {
        // 忽略存储写入异常。
    }
}

export function systemColorTheme(): ColorTheme {
    return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

export function resolveColorTheme(preference: ThemePreference): ColorTheme {
    return preference === 'system' ? systemColorTheme() : preference
}

/** 主题只体现在 <html data-theme> 上，CSS 按该属性切换同名令牌取值。 */
export function applyColorTheme(theme: ColorTheme): void {
    document.documentElement.dataset.theme = theme
}
