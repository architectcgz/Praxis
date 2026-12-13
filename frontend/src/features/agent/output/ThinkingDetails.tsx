import { memo, useState } from 'react'
import { Brain, ChevronRight } from 'lucide-react'
import { MessageMarkdown } from './MarkdownViews'

/** 以无底色编者注风格折叠展示思考：收起/展开保持全宽与左轴零位移，历史默认收起、流式默认展开。 */
export const ThinkingDetails = memo(function ThinkingDetails({ content, streaming = false }: { content: string; streaming?: boolean }) {
    const [expanded, setExpanded] = useState(streaming)
    // 相邻的加粗片段缺少分隔时，Markdown 会把四个星号显示为正文。
    const formattedContent = content.replace(/(\S)\*{4}(?=\S)/g, '$1**\n\n**')
    return (
        <details
            className={`thinking-details${streaming ? ' thinking-details-streaming' : ''}`}
            open={streaming || undefined}
            aria-label="思考内容"
            onToggle={(event) => setExpanded(event.currentTarget.open)}
        >
            <summary className="thinking-toggle" aria-label="展开或收起思考内容" title="展开或收起思考内容">
                <ChevronRight className="thinking-chevron" size={13} strokeWidth={2} aria-hidden="true" />
                <span className="thinking-label">{streaming ? '正在思考' : '思考过程'}</span>
                <span className="thinking-preview" aria-hidden="true">
                    {expanded ? '' : thinkingPreview(formattedContent)}
                </span>
                <Brain className="thinking-mark" size={14} strokeWidth={1.8} aria-hidden="true" />
            </summary>
            {/* 原生 details 只隐藏 DOM，收起时不挂载正文，避免继续解析不断增长的思考。 */}
            {expanded && (
                <div className="thinking-content">
                    <MessageMarkdown content={formattedContent} streaming={streaming} />
                </div>
            )}
        </details>
    )
})

function thinkingPreview(content: string) {
    // 仅剥离 Markdown 行内修饰符，保留标识符中的下划线（如 cancel_subagent、tool_search）。
    const preview = content
        .replace(/[`*~]/g, '')
        .replace(/(^|[^\p{L}\p{N}_])_+|_+(?=$|[^\p{L}\p{N}_])/gu, '$1')
        .replace(/\s+/g, ' ')
        .trim()
    if (preview.length <= 140) return preview || '思考内容'
    return `${preview.slice(0, 140)}…`
}
