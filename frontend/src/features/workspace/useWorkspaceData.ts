import { useCallback, useEffect, useRef, useState } from 'react'
import { getModels, isBindingAvailable, subscribeAgentEvents, subscribeConfigurationEvents, type ModelCatalog } from '../../api'
import { readableError } from '../../shared/errors'
import { useProjectData } from '../project/useProjectData'
import { useSessionCatalog } from '../session/useSessionCatalog'
import { readRememberedSession, rememberSelectedSession } from './sessionPreference'

/** 工作区按 SessionID 维护唯一已打开会话；各会话页持有自己的数据与事件订阅。 */
export function useWorkspaceData() {
    const [selectedSessionID, setSelectedSessionID] = useState(readRememberedSession)
    const [openedSessionIDs, setOpenedSessionIDs] = useState<string[]>([])
    const [catalogLoaded, setCatalogLoaded] = useState(false)
    const [modelCatalog, setModelCatalog] = useState<ModelCatalog>({
        models: [],
        defaultModel: { providerId: '', modelId: '', reasoningLevel: '' },
    })
    const [modelsLoaded, setModelsLoaded] = useState(false)
    const [modelsError, setModelsError] = useState<unknown>()
    const [catalogError, setCatalogError] = useState('')
    const selectedID = useRef(selectedSessionID)
    const openedIDs = useRef<string[]>([])
    const catalogRequest = useRef(0)
    const initialSelectionApplied = useRef(false)
    const { projects, loading: projectsLoading, error: projectsError, refreshProjects, clearError: clearProjectsError } = useProjectData()
    const { sessions, loading: sessionsLoading, error: sessionsError, refreshSessions, updateSessionTitle, clearError: clearSessionsError } = useSessionCatalog()

    const clearError = useCallback(() => {
        setCatalogError('')
        setModelsError(undefined)
        clearProjectsError()
        clearSessionsError()
    }, [clearProjectsError, clearSessionsError])
    const selectSession = useCallback((id: string) => {
        selectedID.current = id
        setSelectedSessionID(id)
        if (id && !openedIDs.current.includes(id)) {
            openedIDs.current = [...openedIDs.current, id]
            setOpenedSessionIDs(openedIDs.current)
        }
    }, [])

    const clearSelectedSession = useCallback((id: string) => {
        const remaining = openedIDs.current.filter((item) => item !== id)
        openedIDs.current = remaining
        setOpenedSessionIDs(remaining)
        if (selectedID.current === id) selectSession(remaining.at(-1) || '')
    }, [selectSession])

    const refreshCatalog = useCallback(async (manual = false) => {
        const requestID = ++catalogRequest.current
        if (!isBindingAvailable()) {
            if (manual) setCatalogError('桌面连接不可用，无法读取工作区。')
            setCatalogLoaded(true)
            return
        }
        try {
            const nextProjects = await refreshProjects()
            if (catalogRequest.current !== requestID || !nextProjects) return
            const values = await refreshSessions(nextProjects.map((item) => item.id))
            if (catalogRequest.current !== requestID || !values) return
            if (!initialSelectionApplied.current) {
                initialSelectionApplied.current = true
                const id = values.some((item) => item.id === selectedID.current) ? selectedID.current : values[0]?.id || ''
                selectSession(id)
            }
            setCatalogError('')
        } catch {
            // 项目和会话目录各自记录查询错误，供工作区统一展示。
        } finally {
            if (catalogRequest.current === requestID) setCatalogLoaded(true)
        }
    }, [refreshProjects, refreshSessions, selectSession])

    useEffect(() => {
        void refreshCatalog()
        return () => { catalogRequest.current += 1 }
    }, [refreshCatalog])
    useEffect(() => {
        if (!isBindingAvailable()) { setModelsLoaded(true); return }
        let active = true
        let receivedUpdate = false
        const unsubscribe = subscribeConfigurationEvents((catalog) => {
            receivedUpdate = true
            setModelCatalog(catalog)
            setModelsError(undefined)
            setModelsLoaded(true)
        })
        void getModels().then((catalog) => {
            // 重载通知比首屏查询更新，不能被尚未返回的查询结果覆盖。
            if (active && !receivedUpdate) { setModelCatalog(catalog); setModelsError(undefined) }
        }, (reason: unknown) => {
            if (active && !receivedUpdate) setModelsError(() => reason)
        }).finally(() => { if (active) setModelsLoaded(true) })
        return () => { active = false; unsubscribe() }
    }, [])
    useEffect(() => { rememberSelectedSession(selectedSessionID) }, [selectedSessionID])
    useEffect(() => {
        const subscriptions = openedSessionIDs.map((id) => subscribeAgentEvents(id, (event) => {
            if (event.kind === 'session_title_changed') updateSessionTitle(id, event.data.title, event.data.updatedAt)
        }))
        return () => subscriptions.forEach((unsubscribe) => unsubscribe())
    }, [openedSessionIDs, updateSessionTitle])

    const dataError = modelsError ?? sessionsError ?? projectsError
    return {
        projects, sessions, selectedSessionID, openedSessionIDs,
        models: modelCatalog.models, defaultModel: modelCatalog.defaultModel,
        selectSession, clearSelectedSession, updateSessionTitle, refreshCatalog,
        bridgeAvailable: isBindingAvailable(), workspaceLoading: !catalogLoaded || !modelsLoaded,
        refreshing: projectsLoading || sessionsLoading,
        error: catalogError || (dataError === undefined ? '' : readableError(dataError)),
        clearError,
    }
}
