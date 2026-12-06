import { useCallback, useMemo } from 'react'
import { flattenCatalogModels, type ModelCatalog, type ModelChoice, type ModelOption } from '../../api'

/**
 * 按“显式会话选择 -> 全局默认模型 -> 目录首个可用模型 -> null”派生有效模型选择；
 * 目录为空时绝不虚构预选，且运行中途切换仅影响下一次提交。
 */
export function resolveEffectiveModelChoice(
    catalog: ModelCatalog | null,
    override: ModelChoice | null,
): {
    models: ModelOption[]
    effectiveChoice: ModelChoice | null
    selectedProviderId: string
    selectedModelId: string
    selectedReasoning: string
} {
    const models = flattenCatalogModels(catalog)
    if (models.length === 0) {
        return {
            models: [],
            effectiveChoice: null,
            selectedProviderId: '',
            selectedModelId: '',
            selectedReasoning: '',
        }
    }

    const matchOption = (choice: ModelChoice | null | undefined): ModelOption | undefined => {
        if (!choice?.providerId || !choice?.modelId) return undefined
        return models.find((item) => item.providerId === choice.providerId && item.modelId === choice.modelId)
    }

    // 允许用户先选 Provider 再选具体模型，此时保留 override.providerId 以便展开该 Provider 列表。
    if (override && override.providerId && !override.modelId) {
        const providerExists = catalog?.providers.some((p) => p.providerId === override.providerId)
        if (providerExists) {
            return {
                models,
                effectiveChoice: null,
                selectedProviderId: override.providerId,
                selectedModelId: '',
                selectedReasoning: '',
            }
        }
    }

    const chosenOption = matchOption(override) ?? matchOption(catalog?.defaultModel) ?? models[0]
    const rawLevel = override && chosenOption.providerId === override.providerId && chosenOption.modelId === override.modelId
        ? override.reasoningLevel
        : catalog?.defaultModel && chosenOption.providerId === catalog.defaultModel.providerId && chosenOption.modelId === catalog.defaultModel.modelId
            ? catalog.defaultModel.reasoningLevel
            : chosenOption.defaultReasoningLevel

    const reasoningLevel = rawLevel && chosenOption.reasoningLevels.includes(rawLevel)
        ? rawLevel
        : (chosenOption.defaultReasoningLevel && chosenOption.reasoningLevels.includes(chosenOption.defaultReasoningLevel)
            ? chosenOption.defaultReasoningLevel
            : (chosenOption.reasoningLevels[0] ?? ''))

    return {
        models,
        effectiveChoice: {
            providerId: chosenOption.providerId,
            modelId: chosenOption.modelId,
            reasoningLevel: reasoningLevel || undefined,
        },
        selectedProviderId: chosenOption.providerId,
        selectedModelId: chosenOption.modelId,
        selectedReasoning: reasoningLevel,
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
        if (!modelId) {
            onModelSelectionChange({ providerId, modelId: '', reasoningLevel: '' })
            return
        }
        const matched = resolved.models.find((item) => item.providerId === providerId && item.modelId === modelId)
        if (!matched) return
        const defaultLevel = matched.defaultReasoningLevel && matched.reasoningLevels.includes(matched.defaultReasoningLevel)
            ? matched.defaultReasoningLevel
            : (matched.reasoningLevels[0] ?? '')
        onModelSelectionChange({
            providerId: matched.providerId,
            modelId: matched.modelId,
            reasoningLevel: defaultLevel || undefined,
        })
    }, [onModelSelectionChange, resolved.models])

    const selectReasoning = useCallback((level: string) => {
        const matched = resolved.models.find(
            (item) => item.providerId === resolved.selectedProviderId && item.modelId === resolved.selectedModelId,
        )
        if (!matched || !matched.reasoningLevels.includes(level)) return
        onModelSelectionChange({
            providerId: matched.providerId,
            modelId: matched.modelId,
            reasoningLevel: level,
        })
    }, [onModelSelectionChange, resolved.models, resolved.selectedModelId, resolved.selectedProviderId])

    return {
        input: draft,
        setInput: onDraftChange,
        models: resolved.models,
        modelChoice: resolved.effectiveChoice,
        selectedProviderID: resolved.selectedProviderId,
        selectedModelID: resolved.selectedModelId,
        reasoning: resolved.selectedReasoning,
        selectModel,
        selectReasoning,
    }
}
