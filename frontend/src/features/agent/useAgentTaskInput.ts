import { useCallback, useMemo } from 'react'
import type { ModelCatalog, ModelChoice, ModelOption, ProviderCatalogGroup } from '../../api'

const EMPTY_PROVIDERS: ProviderCatalogGroup[] = []
const EMPTY_MODELS: ModelOption[] = []

type ResolvedModelSelection = {
    providers: ProviderCatalogGroup[]
    providerModels: ModelOption[]
    selectedProvider: ProviderCatalogGroup | null
    selectedModel: ModelOption | null
    modelChoice: ModelChoice | null
    reasoning: string
}

/**
 * 按“显式会话选择 -> 全局默认模型 -> 目录首个可用模型 -> null”一次性派生有效模型与选择器视图状态；
 * 目录为空时绝不虚构预选，且运行中途切换仅影响下一次提交。
 */
function resolveEffectiveModelChoice(
    catalog: ModelCatalog | null,
    override: ModelChoice | null,
): ResolvedModelSelection {
    const providers = catalog?.providers ?? EMPTY_PROVIDERS
    if (providers.length === 0) {
        return {
            providers: EMPTY_PROVIDERS,
            providerModels: EMPTY_MODELS,
            selectedProvider: null,
            selectedModel: null,
            modelChoice: null,
            reasoning: '',
        }
    }

    const matchPair = (
        choice: ModelChoice | null | undefined,
    ): { provider: ProviderCatalogGroup; model: ModelOption } | undefined => {
        if (!choice?.providerId || !choice?.modelId) return undefined
        const provider = providers.find((item) => item.providerId === choice.providerId)
        const model = provider?.models.find((item) => item.modelId === choice.modelId)
        return provider && model ? { provider, model } : undefined
    }

    const firstPair = (): { provider: ProviderCatalogGroup; model: ModelOption } | undefined => {
        for (const provider of providers) {
            const firstModel = provider.models[0]
            if (firstModel) return { provider, model: firstModel }
        }
        return undefined
    }

    const matched = matchPair(override) ?? matchPair(catalog?.defaultModel) ?? firstPair()
    if (!matched) {
        return {
            providers,
            providerModels: EMPTY_MODELS,
            selectedProvider: null,
            selectedModel: null,
            modelChoice: null,
            reasoning: '',
        }
    }

    const { provider: selectedProvider, model: selectedModel } = matched
    const rawLevel = override
        && selectedModel.providerId === override.providerId
        && selectedModel.modelId === override.modelId
        ? override.reasoningLevel
        : catalog?.defaultModel
            && selectedModel.providerId === catalog.defaultModel.providerId
            && selectedModel.modelId === catalog.defaultModel.modelId
            ? catalog.defaultModel.reasoningLevel
            : selectedModel.defaultReasoningLevel

    const reasoning = rawLevel && selectedModel.reasoningLevels.includes(rawLevel)
        ? rawLevel
        : (selectedModel.defaultReasoningLevel && selectedModel.reasoningLevels.includes(selectedModel.defaultReasoningLevel)
            ? selectedModel.defaultReasoningLevel
            : (selectedModel.reasoningLevels[0] ?? ''))

    return {
        providers,
        providerModels: selectedProvider.models,
        selectedProvider,
        selectedModel,
        modelChoice: {
            providerId: selectedModel.providerId,
            modelId: selectedModel.modelId,
            reasoningLevel: reasoning || undefined,
        },
        reasoning,
    }
}

export function useAgentTaskInput(
    catalog: ModelCatalog | null,
    draft: string,
    modelSelection: ModelChoice | null,
    onDraftChange: (text: string) => void,
    onModelSelectionChange: (choice: ModelChoice | null) => void,
) {
    const resolved = useMemo(
        () => resolveEffectiveModelChoice(catalog, modelSelection),
        [catalog, modelSelection],
    )

    const selectModel = useCallback((providerId: string, modelId: string) => {
        const provider = resolved.providers.find((item) => item.providerId === providerId)
        const matched = provider?.models.find((item) => item.modelId === modelId)
        if (!matched) return
        const defaultLevel = matched.defaultReasoningLevel && matched.reasoningLevels.includes(matched.defaultReasoningLevel)
            ? matched.defaultReasoningLevel
            : (matched.reasoningLevels[0] ?? '')
        onModelSelectionChange({
            providerId: matched.providerId,
            modelId: matched.modelId,
            reasoningLevel: defaultLevel || undefined,
        })
    }, [onModelSelectionChange, resolved.providers])

    const selectReasoning = useCallback((level: string) => {
        const matched = resolved.selectedModel
        if (!matched || !matched.reasoningLevels.includes(level)) return
        onModelSelectionChange({
            providerId: matched.providerId,
            modelId: matched.modelId,
            reasoningLevel: level,
        })
    }, [onModelSelectionChange, resolved.selectedModel])

    return {
        input: draft,
        setInput: onDraftChange,
        providers: resolved.providers,
        providerModels: resolved.providerModels,
        selectedProvider: resolved.selectedProvider,
        selectedModel: resolved.selectedModel,
        modelChoice: resolved.modelChoice,
        reasoning: resolved.reasoning,
        selectModel,
        selectReasoning,
    }
}
