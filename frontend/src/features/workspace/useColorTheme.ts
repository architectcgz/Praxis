import { useCallback, useEffect, useEffectEvent, useState } from 'react'
import {
    applyColorTheme,
    readThemePreference,
    resolveColorTheme,
    systemColorTheme,
    writeThemePreference,
    type ColorTheme,
    type ThemePreference,
} from './themePreference'

export type ColorThemeController = {
    preference: ThemePreference
    resolvedTheme: ColorTheme
    setPreference: (next: ThemePreference) => void
    cycleTheme: () => void
}

const THEME_CYCLE: readonly ThemePreference[] = ['light', 'dark', 'system']

/** 管理浅色 / 深色 / 跟随系统三态主题偏好，并实时响应 prefers-color-scheme 变化。 */
export function useColorTheme(): ColorThemeController {
    const [preference, setPreferenceState] = useState<ThemePreference>(readThemePreference)
    const [systemTheme, setSystemTheme] = useState<ColorTheme>(systemColorTheme)

    const resolvedTheme: ColorTheme = preference === 'system' ? systemTheme : resolveColorTheme(preference)

    useEffect(() => {
        applyColorTheme(resolvedTheme)
    }, [resolvedTheme])

    const handleSystemChange = useEffectEvent(() => {
        setSystemTheme(systemColorTheme())
    })

    useEffect(() => {
        const query = window.matchMedia('(prefers-color-scheme: dark)')
        const listener = () => handleSystemChange()
        query.addEventListener('change', listener)
        return () => query.removeEventListener('change', listener)
    }, [])

    const setPreference = useCallback((next: ThemePreference) => {
        writeThemePreference(next)
        setPreferenceState(next)
    }, [])

    const cycleTheme = useCallback(() => {
        setPreferenceState((current) => {
            const index = THEME_CYCLE.indexOf(current)
            const next = THEME_CYCLE[(index + 1) % THEME_CYCLE.length]
            writeThemePreference(next)
            return next
        })
    }, [])

    return {
        preference,
        resolvedTheme,
        setPreference,
        cycleTheme,
    }
}
