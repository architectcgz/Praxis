import { Folder, FolderPlus, Monitor, Moon, Sun } from 'lucide-react'
import { useColorTheme } from './useColorTheme'
import type { ThemePreference } from './themePreference'

export type WorkspaceRailProps = {
    navigationOpen: boolean
    canCreateProject: boolean
    onToggleNavigation: () => void
    onOpenNewProject: () => void
}

const themeLabels: Record<ThemePreference, string> = {
    light: '主题：白昼薄雾（点击切换为深空暮色）',
    dark: '主题：深空暮色（点击切换为跟随系统）',
    system: '主题：跟随系统（点击切换为白昼薄雾）',
}

/** 精简左侧功能导轨：仅保留真实能力入口（项目目录开关、注册项目、浅/深/跟随系统三态主题切换），无空占位页。 */
export function WorkspaceRail({
    navigationOpen,
    canCreateProject,
    onToggleNavigation,
    onOpenNewProject,
}: WorkspaceRailProps) {
    const { preference, cycleTheme } = useColorTheme()
    const themeLabel = themeLabels[preference]

    return (
        <aside className="app-rail" aria-label="工作区主导航">
            <div className="rail-logo" aria-hidden="true">P</div>

            <button
                className={`rail-btn ${navigationOpen ? 'is-open' : ''}`}
                type="button"
                title={navigationOpen ? '收起项目目录 (Ctrl+K)' : '展开项目目录 (Ctrl+K)'}
                aria-label={navigationOpen ? '收起项目目录' : '展开项目目录'}
                aria-expanded={navigationOpen}
                aria-controls={navigationOpen ? 'workspace-navigation' : undefined}
                onClick={onToggleNavigation}
            >
                <Folder size={17} strokeWidth={1.8} aria-hidden="true" />
            </button>

            <button
                className="rail-btn"
                type="button"
                title="注册本地项目"
                aria-label="注册本地项目"
                disabled={!canCreateProject}
                onClick={onOpenNewProject}
            >
                <FolderPlus size={17} strokeWidth={1.8} aria-hidden="true" />
            </button>

            <div className="rail-spacer" />
            <div className="rail-sep" aria-hidden="true" />

            <button
                className="rail-btn"
                type="button"
                title={themeLabel}
                aria-label={themeLabel}
                onClick={cycleTheme}
            >
                {preference === 'light'
                    ? <Sun size={17} strokeWidth={1.8} aria-hidden="true" />
                    : preference === 'dark'
                        ? <Moon size={17} strokeWidth={1.8} aria-hidden="true" />
                        : <Monitor size={17} strokeWidth={1.8} aria-hidden="true" />}
            </button>
        </aside>
    )
}
