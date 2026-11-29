import { useCallback, useState } from 'react'
import type { ModelOption, ModelSelection } from '../../api'

/** 未手动选择时跟随应用默认模型；局部覆盖只用于下一次提交，不改变正在执行的 Run。 */
export function useAgentTaskInput(models: ModelOption[], defaultModel: ModelSelection) {
    const [input, setInput] = useState('')
    const [override, setOverride] = useState<ModelSelection | null>(null)
    const selection = override ?? defaultModel

    const selectModel = useCallback((providerId: string, modelId: string) => {
        if (!modelId) {
            setOverride({ providerId, modelId: '', reasoningLevel: '' })
            return
        }
        const model = models.find((item) => item.providerId === providerId && item.modelId === modelId)
        if (model) {
            setOverride({ providerId, modelId, reasoningLevel: model.defaultReasoningLevel })
        }
    }, [models])

    const selectReasoning = useCallback((level: string) => {
        const model = models.find((item) => item.providerId === selection.providerId && item.modelId === selection.modelId)
        if (model?.reasoningLevels.includes(level)) {
            setOverride({ ...selection, reasoningLevel: level })
        }
    }, [models, selection])

    return {
        input, setInput, selectModel, selectReasoning,
        modelSelection: selection,
        selectedProviderID: selection.providerId,
        selectedModelID: selection.modelId,
        reasoning: selection.reasoningLevel,
    }
}
