import { Events } from '@wailsio/runtime'
import type { ModelCatalogResponse } from '../../bindings/praxis/wails/bindings'
import { getConfigurationBinding, isBindingAvailable } from './bindings'

export type ModelOption = {
    providerId: string
    modelId: string
    label: string
    providerName: string
    reasoningLevels: string[]
    defaultReasoningLevel: string
}

export type ModelSelection = { providerId: string; modelId: string; reasoningLevel: string }
export type ModelCatalog = { models: ModelOption[]; defaultModel: ModelSelection }

export async function getModels(): Promise<ModelCatalog> {
    const catalog = await getConfigurationBinding().GetModels()
    return { models: normalizeModelOptions(catalog.models), defaultModel: catalog.defaultModel }
}

export function subscribeConfigurationEvents(listener: (catalog: ModelCatalog) => void) {
    if (!isBindingAvailable()) return () => { }
    return Events.On('praxis:configuration', (notification) => {
        const catalog = notification.data as ModelCatalogResponse
        listener({ models: normalizeModelOptions(catalog.models), defaultModel: catalog.defaultModel })
    })
}

export function reloadConfig() {
    return getConfigurationBinding().Reload()
}

export function normalizeModelOptions(value: readonly {
    providerId: string
    modelId: string
    label: string
    providerName: string
    reasoningLevels?: string[] | null
    defaultReasoningLevel?: string | null
}[] | null | undefined): ModelOption[] {
    if (!value) return []
    return value.map((model) => ({
        providerId: model.providerId,
        modelId: model.modelId,
        label: model.label,
        providerName: model.providerName,
        reasoningLevels: model.reasoningLevels ?? [],
        defaultReasoningLevel: model.defaultReasoningLevel ?? '',
    }))
}
