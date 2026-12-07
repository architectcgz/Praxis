import type { ReactNode } from 'react'

export type DateTimeFormat = 'date' | 'datetime'

export type FormattedDateTime = {
    valid: boolean
    raw: string
    formatted: string
}

export type DateTimeProps = {
    value?: string | null
    format?: DateTimeFormat
    fallback?: ReactNode
    className?: string
    title?: string
    /** 允许调用方用任意 ReactNode 包装默认渲染结果或自定义展示结构。 */
    children?: (content: ReactNode, info: FormattedDateTime) => ReactNode
}

const formatterCache: Partial<Record<DateTimeFormat, Intl.DateTimeFormat>> = {}

function getFormatter(format: DateTimeFormat): Intl.DateTimeFormat {
    const cached = formatterCache[format]
    if (cached) return cached
    const next = format === 'date'
        ? new Intl.DateTimeFormat('zh-CN', {
            year: 'numeric',
            month: 'short',
            day: 'numeric',
        })
        : new Intl.DateTimeFormat('zh-CN', {
            year: 'numeric',
            month: '2-digit',
            day: '2-digit',
            hour: '2-digit',
            minute: '2-digit',
            second: '2-digit',
        })
    formatterCache[format] = next
    return next
}

/** 统一解析并格式化日期/时间戳，缓存 Intl.DateTimeFormat 实例避免重复构造。 */
export function formatDateTime(value?: string | null, format: DateTimeFormat = 'datetime'): FormattedDateTime {
    const raw = typeof value === 'string' ? value.trim() : ''
    if (!raw) {
        return { valid: false, raw: '', formatted: '' }
    }
    const date = new Date(raw)
    if (Number.isNaN(date.getTime())) {
        return { valid: false, raw, formatted: '' }
    }
    return {
        valid: true,
        raw,
        formatted: getFormatter(format).format(date),
    }
}

/**
 * 统一日期/时间展示组件：
 * 不绑定固定外观样式，默认输出语义化 <time>，并支持通过 fallback 或 children 传入任意 ReactNode 自定义样式与结构。
 */
export function DateTime({
    value,
    format = 'datetime',
    fallback = null,
    className,
    title,
    children,
}: DateTimeProps) {
    const info = formatDateTime(value, format)
    const content: ReactNode = info.valid
        ? (
            <time className={className} dateTime={info.raw} title={title ?? info.raw}>
                {info.formatted}
            </time>
        )
        : className && fallback !== null && fallback !== undefined
            ? <span className={className}>{fallback}</span>
            : fallback

    return children ? <>{children(content, info)}</> : <>{content}</>
}
