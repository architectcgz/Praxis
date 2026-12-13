import { useCallback, useEffect, useEffectEvent, useState } from 'react'
import {
    applyColorTheme,
    readThemePreference,
    systemColorTheme,
    writeThemePreference,
    type ColorTheme,
    type ThemePreference,
} from './themePreference'

export type ColorThemeController = {
    preference: ThemePreference
    cycleTheme: () => void
}

const THEME_CYCLE: readonly ThemePreference[] = ['light', 'dark', 'system']

/** 管理浅色 / 深色 / 跟随系统三态主题偏好，并实时响应 prefers-color-scheme 变化。 */
export function useColorTheme(): ColorThemeController {
    const [preference, setPreference] = useState<ThemePreference>(readThemePreference)
    const [systemTheme, setSystemTheme] = useState<ColorTheme>(systemColorTheme)

    const resolvedTheme: ColorTheme = preference === 'system' ? systemTheme : preference

    useEffect(() => {
        applyColorTheme(resolvedTheme)
    }, [resolvedTheme])

    useEffect(() => {
        writeThemePreference(preference)
    }, [preference])

    const handleSystemChange = useEffectEvent(() => {
        setSystemTheme(systemColorTheme())
    })

    useEffect(() => {
        const query = window.matchMedia('(prefers-color-scheme: dark)')
        const listener = () => handleSystemChange()
        query.addEventListener('change', listener)
        return () => query.removeEventListener('change', listener)
    }, [])

    const cycleTheme = useCallback(() => {
        setPreference((current) => {
            const index = THEME_CYCLE.indexOf(current)
            return THEME_CYCLE[(index + 1) % THEME_CYCLE.length]
        })
    }, [])

    return {
        preference,
        cycleTheme,
    }
}
