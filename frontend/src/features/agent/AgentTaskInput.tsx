import { useEffect, useId, useLayoutEffect, type CSSProperties, type KeyboardEvent, type RefObject } from 'react'
import { ArrowUp, Brain, ChevronDown, Cpu, Server, Square } from 'lucide-react'
import type { ApprovalMode, ModelCatalog, ModelOption, SessionApprovalState } from '../../api'
import { ApprovalModeSelect } from './ApprovalModeSelect'
import { useSlashCommandMenu } from './SlashCommandMenu'
import { useInputPickers } from './useInputPickers'

export type AgentTaskInputProps = {
    inputRef: RefObject<HTMLTextAreaElement | null>
    sessionId: string
    approvalState: SessionApprovalState | null
    onChangeApprovalMode: (mode: ApprovalMode | null) => Promise<void>
    active: boolean
    readOnly: boolean
    input: string
    setInput: (value: string) => void
    catalog: ModelCatalog | null
    models: ModelOption[]
    selectedProviderID: string
    selectedModelID: string
    reasoning: string
    busy: boolean
    disabled?: boolean
    stopping?: boolean
    onSend: () => void
    onStop: () => void
    onModelChange: (providerId: string, modelId: string) => void
    onReasoningChange: (level: string) => void
    commands: readonly { name: string; description: string }[]
    onCommand: (name: string) => Promise<boolean>
}

export function AgentTaskInput({
    inputRef,
    sessionId,
    approvalState,
    onChangeApprovalMode,
    active,
    readOnly,
    input,
    setInput,
    catalog,
    models,
    selectedProviderID,
    selectedModelID,
    reasoning,
    busy,
    disabled = false,
    stopping = false,
    onSend,
    onStop,
    onModelChange,
    onReasoningChange,
    commands,
    onCommand,
}: AgentTaskInputProps) {
    const inputID = useId()
    const providerMenuID = useId()
    const modelMenuID = useId()
    const reasoningPickerID = useId()
    const reasoningSliderID = useId()

    const interactionDisabled = busy || disabled
    const hasModels = models.length > 0
    const slash = useSlashCommandMenu(input, setInput, commands, onCommand, interactionDisabled, inputRef)
    const providerGroups = catalog?.providers ?? []
    const providerModels = models.filter((model) => !selectedProviderID || model.providerId === selectedProviderID)
    const selectedProvider = providerGroups.find((provider) => provider.providerId === selectedProviderID)
    const selectedModel = models.find((model) => model.providerId === selectedProviderID && model.modelId === selectedModelID)
    const reasoningLevels = selectedModel?.reasoningLevels ?? []
    const reasoningAvailable = reasoningLevels.length > 0
    const selectedReasoningIndex = Math.max(0, reasoningLevels.indexOf(reasoning))
    const selectedReasoning = reasoningLevels[selectedReasoningIndex] || '无推理'
    const reasoningProgress = reasoningLevels.length > 1
        ? `${(selectedReasoningIndex / (reasoningLevels.length - 1)) * 100}%`
        : '100%'

    // 允许在运行中自由调整模型与推理档位供下次提交，仅在关闭/删除禁用态锁定选择器。
    const {
        openPicker,
        togglePicker,
        closePickers,
        providerPickerRef,
        modelPickerRef,
        reasoningPickerRef,
        approvalPickerRef,
    } = useInputPickers({ busy: disabled, hasModels, reasoningAvailable })

    const providerPickerOpen = openPicker === 'provider'
    const modelPickerOpen = openPicker === 'model'
    const reasoningPickerOpen = openPicker === 'reasoning'
    const approvalPickerOpen = openPicker === 'approval'

    useEffect(() => {
        if (!interactionDisabled && inputRef.current?.getClientRects().length && document.activeElement === document.body) {
            inputRef.current.focus({ preventScroll: true })
        }
    }, [interactionDisabled, inputRef])

    useLayoutEffect(() => {
        const textarea = inputRef.current
        if (!textarea) return
        textarea.style.height = 'auto'
        const contentHeight = textarea.scrollHeight
        const maxHeight = Number.parseFloat(window.getComputedStyle(textarea).maxHeight)
        if (Number.isFinite(maxHeight) && contentHeight > maxHeight) {
            textarea.style.height = `${maxHeight}px`
            textarea.style.overflowY = 'auto'
            return
        }
        textarea.style.height = `${contentHeight}px`
        textarea.style.overflowY = 'hidden'
    }, [input, inputRef])

    const trimmed = input.trim()
    const sendDisabled = interactionDisabled || !trimmed

    const handleInputKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
        if (slash.handleKeyDown(event) || event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return
        event.preventDefault()
        if (!sendDisabled) onSend()
    }

    return (
        <div className="command-band">
            {slash.menu}
            <div className="composer-shell">
                <textarea
                    className="composer-textarea"
                    id={inputID}
                    aria-label="执行输入"
                    role="combobox"
                    aria-autocomplete="list"
                    aria-controls={slash.menuOpen ? slash.menuID : undefined}
                    aria-expanded={slash.menuOpen}
                    aria-activedescendant={slash.selectedOptionID}
                    ref={inputRef}
                    value={input}
                    onChange={(event) => slash.changeInput(event.target.value)}
                    onKeyDown={handleInputKeyDown}
                    placeholder={
                        readOnly ? '当前项目只读，可浏览历史记录' : disabled
                            ? '当前会话正在关闭或所属项目正在删除，暂不可提交'
                            : active
                                ? '主任务执行中，可点击停止或先编写草稿（/new 新建会话）'
                                : '向主代理发送任务（Enter 发送，Shift+Enter 换行，/new 新建，/compact 压缩）'
                    }
                    disabled={interactionDisabled}
                    rows={1}
                />
                <div className="composer-tools">
                    <div className={`composer-select-picker composer-provider-picker ${!hasModels ? 'is-disabled' : ''}`} ref={providerPickerRef}>
                        <button
                            className="composer-select-trigger composer-provider-trigger"
                            type="button"
                            title={hasModels ? (selectedProvider?.providerName || '选择 Provider') : '未配置可用模型'}
                            aria-label={hasModels ? (selectedProvider ? `Provider: ${selectedProvider.providerName}` : '选择 Provider') : '未配置可用模型'}
                            aria-expanded={providerPickerOpen}
                            aria-haspopup="menu"
                            aria-controls={providerPickerOpen ? providerMenuID : undefined}
                            onClick={() => togglePicker('provider')}
                            disabled={disabled || !hasModels}
                        >
                            <Server size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>{hasModels ? (selectedProvider?.providerName || '选择 Provider') : '未配置 Provider'}</span>
                            <ChevronDown className={`composer-select-chevron ${providerPickerOpen ? 'is-open' : ''}`} size={13} strokeWidth={2} aria-hidden="true" />
                        </button>
                        {providerPickerOpen && (
                            <div className="model-picker-menu" id={providerMenuID} role="menu" aria-label="Provider 选择">
                                {providerGroups.map((provider) => (
                                    <button
                                        className={`model-picker-option ${provider.providerId === selectedProviderID ? 'is-selected' : ''}`}
                                        type="button"
                                        role="menuitem"
                                        tabIndex={-1}
                                        key={provider.providerId}
                                        aria-current={provider.providerId === selectedProviderID ? 'true' : undefined}
                                        onClick={() => {
                                            if (provider.providerId !== selectedProviderID) {
                                                const firstModel = provider.models[0]
                                                onModelChange(provider.providerId, firstModel?.modelId ?? '')
                                            }
                                            closePickers()
                                            providerPickerRef.current?.querySelector('button')?.focus({ preventScroll: true })
                                        }}
                                    >
                                        <span className="model-picker-option-label">{provider.providerName}</span>
                                        <span className="model-picker-option-provider">{provider.providerId}</span>
                                    </button>
                                ))}
                            </div>
                        )}
                    </div>

                    <div className={`composer-select-picker composer-model-picker ${!hasModels ? 'is-disabled' : ''}`} ref={modelPickerRef}>
                        <button
                            className="composer-select-trigger composer-model-trigger"
                            type="button"
                            title={hasModels ? (selectedModel ? `${selectedModel.label} · ${selectedModel.providerName}` : '选择模型') : '未配置可用模型，请检查 .praxis/config/models.json'}
                            aria-label={hasModels ? (selectedModel ? `模型: ${selectedModel.label}` : '选择模型') : '未配置可用模型'}
                            aria-expanded={modelPickerOpen}
                            aria-haspopup="menu"
                            aria-controls={modelPickerOpen ? modelMenuID : undefined}
                            onClick={() => togglePicker('model')}
                            disabled={disabled || !hasModels}
                        >
                            <Cpu size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>{hasModels ? (selectedModel?.label || '选择模型') : '未配置可用模型'}</span>
                            <ChevronDown className={`composer-select-chevron ${modelPickerOpen ? 'is-open' : ''}`} size={13} strokeWidth={2} aria-hidden="true" />
                        </button>
                        {modelPickerOpen && (
                            <div className="model-picker-menu" id={modelMenuID} role="menu" aria-label="模型选择">
                                {providerModels.map((model) => {
                                    const selected = model.providerId === selectedProviderID && model.modelId === selectedModelID
                                    return (
                                        <button
                                            className={`model-picker-option ${selected ? 'is-selected' : ''}`}
                                            type="button"
                                            role="menuitem"
                                            tabIndex={-1}
                                            key={`${model.providerId}:${model.modelId}`}
                                            aria-current={selected ? 'true' : undefined}
                                            onClick={() => {
                                                onModelChange(model.providerId, model.modelId)
                                                closePickers()
                                                modelPickerRef.current?.querySelector('button')?.focus({ preventScroll: true })
                                            }}
                                        >
                                            <span className="model-picker-option-label">{model.label}</span>
                                            <span className="model-picker-option-provider">{model.providerName}</span>
                                        </button>
                                    )
                                })}
                            </div>
                        )}
                    </div>

                    <div className={`composer-select-picker composer-reasoning-picker ${reasoningAvailable ? '' : 'is-disabled'}`} ref={reasoningPickerRef}>
                        <button
                            className="composer-select-trigger composer-reasoning-trigger"
                            type="button"
                            title={reasoningAvailable ? `推理档位: ${selectedReasoning}` : '此模型不支持推理档位调节'}
                            aria-label={reasoningAvailable ? `推理档位: ${selectedReasoning}` : '此模型不支持推理档位调节'}
                            aria-expanded={reasoningPickerOpen}
                            aria-controls={reasoningPickerOpen ? reasoningPickerID : undefined}
                            onClick={() => togglePicker('reasoning')}
                            disabled={disabled || !reasoningAvailable}
                        >
                            <Brain size={14} strokeWidth={1.8} aria-hidden="true" />
                            <span>{selectedReasoning}</span>
                            <ChevronDown className={`composer-select-chevron ${reasoningPickerOpen ? 'is-open' : ''}`} size={13} strokeWidth={2} aria-hidden="true" />
                        </button>
                        {reasoningPickerOpen && (
                            <div className="thinking-intensity-picker" id={reasoningPickerID} role="group" aria-label="推理档位">
                                <output htmlFor={reasoningSliderID}>{selectedReasoning}</output>
                                <input
                                    className="thinking-intensity-slider"
                                    id={reasoningSliderID}
                                    type="range"
                                    min="0"
                                    max={Math.max(0, reasoningLevels.length - 1)}
                                    step="1"
                                    value={selectedReasoningIndex}
                                    disabled={disabled}
                                    aria-label="推理档位"
                                    style={{ '--thinking-intensity-progress': reasoningProgress } as CSSProperties}
                                    onChange={(event) => onReasoningChange(reasoningLevels[Number(event.target.value)])}
                                />
                                <div
                                    className="thinking-intensity-labels"
                                    aria-hidden="true"
                                    style={{ '--thinking-level-count': reasoningLevels.length } as CSSProperties}
                                >
                                    {reasoningLevels.map((level) => <span key={level}>{level}</span>)}
                                </div>
                            </div>
                        )}
                    </div>

                    <ApprovalModeSelect
                        key={sessionId}
                        settings={approvalState}
                        disabled={disabled}
                        pickerRef={approvalPickerRef}
                        open={approvalPickerOpen}
                        onToggle={() => togglePicker('approval')}
                        onClose={() => {
                            closePickers()
                            approvalPickerRef.current?.querySelector('button')?.focus({ preventScroll: true })
                        }}
                        onChangeMode={onChangeApprovalMode}
                    />

                    <div className="composer-send-controls">
                        {active && (
                            <button
                                className="composer-submit composer-submit-danger"
                                type="button"
                                title="停止当前主任务（同步停止全部活跃子代理）"
                                aria-label="停止当前主任务"
                                onClick={onStop}
                                disabled={disabled || stopping}
                            >
                                <Square size={14} strokeWidth={2.1} aria-hidden="true" />
                            </button>
                        )}
                        <button
                            className="composer-submit"
                            type="button"
                            title={active ? '主任务执行中，发送将被拒绝并保留草稿' : '发送输入（Enter）'}
                            aria-label="发送输入"
                            onClick={onSend}
                            disabled={sendDisabled}
                        >
                            <ArrowUp size={16} strokeWidth={2.1} aria-hidden="true" />
                        </button>
                    </div>
                </div>
            </div>
        </div>
    )
}
