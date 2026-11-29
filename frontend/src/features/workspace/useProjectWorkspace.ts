import { useCallback } from 'react'
import { useSessionCommands } from '../session/useSessionCommands'
import { useWorkspaceData } from './useWorkspaceData'
export function useProjectWorkspace() {
    const data = useWorkspaceData()
    const commands = useSessionCommands({
        bridgeAvailable: data.bridgeAvailable,
        selectedSessionID: data.selectedSessionID,
        refreshCatalog: data.refreshCatalog,
        clearSelectedSession: data.clearSelectedSession,
        selectSession: data.selectSession,
        updateSessionTitle: data.updateSessionTitle,
    })
    const { clearError: clearDataError } = data
    const { clearError: clearCommandError } = commands
    const clearError = useCallback(() => {
        clearDataError()
        clearCommandError()
    }, [clearDataError, clearCommandError])
    return { ...data, ...commands, error: commands.error || data.error, clearError }
}
