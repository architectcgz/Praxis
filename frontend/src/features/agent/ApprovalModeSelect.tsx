import { useId, useRef, useState, type RefObject } from 'react'
import { ChevronDown, ShieldCheck } from 'lucide-react'
import { ApprovalMode, type SessionApprovalState } from '../../api'
import { readableError } from '../../shared/errors'

export type ApprovalModeSelectProps = {
    settings: SessionApprovalState | null
    disabled: boolean
    pickerRef: RefObject<HTMLDivElement | null>
    open: boolean
    onToggle: () => void
    onClose: () => void
    onChangeMode: (mode: ApprovalMode | null) => Promise<void>
}

const modeShortLabels: Record<ApprovalMode, string> = {
    '': '审批不可用',
    ask: 'ask',
    auto: 'auto',
    bypass: 'bypass',
}

/** 会话级审批策略选择器：支持 ask / auto / bypass 及恢复继承全局，立即生效于后续新操作。 */
export function ApprovalModeSelect({
    settings,
    disabled,
    pickerRef,
    open,
    onToggle,
    onClose,
    onChangeMode,
}: ApprovalModeSelectProps) {
    const menuID = useId()
    const [saving, setSaving] = useState(false)
    const [error, setError] = useState('')
    const savingRef = useRef(false)

    const save = async (mode: ApprovalMode | null) => {
        if (savingRef.current || !settings) return
        onClose()
        savingRef.current = true
        setSaving(true)
        setError('')
        try {
            await onChangeMode(mode)
        } catch (err) {
            setError(readableError(err))
        } finally {
            savingRef.current = false
            setSaving(false)
        }
    }

    const title = settings
        ? `当前会话有效审批策略：${settings.effectiveMode}（${settings.sessionMode ? '本会话覆盖' : `继承全局 ${settings.globalMode}`}）。切换后立即影响后续新操作，不影响已发起的审批。ask 逐项人工确认；auto 由模型自动评估并在不确定时转人工；bypass 跳过审批（但不可使用已禁用工具）。`
        : '正在读取会话审批策略'
    const unavailable = disabled || saving || !settings
    const label = saving ? '保存中…' : settings ? modeShortLabels[settings.effectiveMode] : '审批不可用'
    const options: { mode: ApprovalMode | null; label: string; description: string }[] = [
        { mode: null, label: '继承全局', description: settings?.globalMode ?? '' },
        { mode: ApprovalMode.ApprovalAsk, label: 'ask', description: '人工确认' },
        { mode: ApprovalMode.ApprovalAuto, label: 'auto', description: '模型自动评估' },
        { mode: ApprovalMode.ApprovalBypass, label: 'bypass', description: '跳过审批' },
    ]

    return (
        <div className={`composer-select-picker composer-approval-mode ${unavailable ? 'is-disabled' : ''}`} ref={pickerRef}>
            <button
                className="composer-select-trigger composer-approval-trigger"
                type="button"
                title={title}
                aria-label={`会话审批模式：${label}`}
                aria-busy={saving}
                aria-expanded={open}
                aria-haspopup="menu"
                aria-controls={open ? menuID : undefined}
                disabled={unavailable}
                onClick={onToggle}
            >
                <ShieldCheck size={15} strokeWidth={1.8} aria-hidden="true" />
                <span>{label}</span>
                <ChevronDown className={`composer-select-chevron ${open ? 'is-open' : ''}`} size={14} strokeWidth={2} aria-hidden="true" />
            </button>
            {open && settings && (
                <div className="model-picker-menu" id={menuID} role="menu" aria-label="选择会话审批模式">
                    {options.map((option) => {
                        const selected = (settings.sessionMode ?? null) === option.mode
                        return (
                            <button
                                className={`model-picker-option ${selected ? 'is-selected' : ''}`}
                                type="button"
                                role="menuitem"
                                tabIndex={-1}
                                key={option.mode ?? 'inherit'}
                                aria-current={selected ? 'true' : undefined}
                                onClick={() => void save(option.mode)}
                            >
                                <span className="model-picker-option-label">{option.label}</span>
                                <span className="model-picker-option-provider">{option.description}</span>
                            </button>
                        )
                    })}
                </div>
            )}
            {error && (
                <span role="alert" className="composer-approval-error">
                    <span>{error}</span>
                </span>
            )}
        </div>
    )
}
