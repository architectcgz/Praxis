import { useState } from 'react'
import { Terminal } from 'lucide-react'
import { CopyIconButton } from '../CopyIconButton'
import { isDiffContent } from '../MarkdownViews'
import {
    defineLedgerTool,
    extractPrimaryText,
    formatByteSize,
    isOpenByDefault,
    normalizeDisplayPath,
    readNumber,
    readString,
    type ToolBaseState,
    type ToolPanelModel,
} from './definition'
import { SpillPathBanner } from './shared'

const INLINE_COMMAND_LIMIT = 64
const PREVIEW_LINE_LIMIT = 16

type TerminalToolModel = ToolPanelModel & {
    prompt: string
    command: string
    workdir: string
    output: string
    lines: string[]
    exitCode?: number
    outputSize?: number
    spillPath?: string
    truncated: boolean
}

function parseTerminalTool(base: ToolBaseState): TerminalToolModel {
    const label = '终端'
    const name = base.name || 'bash'
    const prompt = name === 'powershell' ? 'PS>' : '$'
    const result = base.resultObj ?? {}
    const command = readString(base.inputObj, 'command')
    const rawWorkdir = readString(base.inputObj, 'path')
    const workdir = rawWorkdir && rawWorkdir !== '.' ? normalizeDisplayPath(rawWorkdir) : ''
    const output = extractPrimaryText(result) ?? base.resultText
    const lines = output.trim() ? output.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n') : []
    const exitCode = readNumber(result, 'exitCode')
    const outputSize = readNumber(result, 'size')
    const truncated = result.truncated === true || Boolean(base.spillPath)

    let status = base.status
    let statusLabel = base.statusLabel
    let notice = base.notice
    if (!base.error && base.hasResult && exitCode !== undefined && exitCode !== 0) {
        // 契约明确约定：终端命令非零退出码不是工具系统错误，工具已正常执行完毕并交付输出与退出码。
        status = 'completed'
        statusLabel = `退出码 ${exitCode}`
        notice = `命令已执行完成，进程返回非零退出码 ${exitCode}。`
    }

    const commandPreview = (command || label).split(/\r?\n/)[0]

    return {
        name,
        label,
        prompt,
        summary: commandPreview,
        status,
        statusLabel,
        notice,
        error: base.error,
        hasResult: base.hasResult,
        command,
        workdir,
        output,
        lines,
        exitCode,
        outputSize,
        spillPath: base.spillPath,
        truncated,
    }
}

function PatchCommand({ content }: { content: string }) {
    return content.split('\n').map((line, index) => {
        const kind = line.startsWith('+') && !line.startsWith('+++')
            ? 'add'
            : line.startsWith('-') && !line.startsWith('---')
                ? 'del'
                : line.startsWith('@@')
                    ? 'hunk'
                    : 'context'
        return (
            <span className="output-terminal-command-line instrument-line" data-kind={kind} key={`${index}-${line}`}>
                {line || ' '}
            </span>
        )
    })
}

function TerminalToolBody({ model, sessionId }: { model: TerminalToolModel; sessionId?: string }) {
    const [expanded, setExpanded] = useState(false)
    const lines = model.lines
    const shown = expanded ? lines : lines.slice(0, PREVIEW_LINE_LIMIT)
    const running = model.status === 'running'
    const awaitingApproval = model.status === 'awaiting_approval'
    const commandText = model.command || model.summary
    const singleLine = !/[\r\n]/.test(commandText)
    const workdir = model.workdir
    const showCommand = awaitingApproval || !singleLine || commandText.length > INLINE_COMMAND_LIMIT || Boolean(workdir)

    return (
        <>
            {showCommand && (
                <div className="output-command-bar">
                    <pre className="output-command" tabIndex={0} aria-label={awaitingApproval ? '待执行命令' : '完整命令'}>
                        <span className="output-command-prompt" aria-hidden="true">{model.prompt}</span>
                        {isDiffContent(commandText) ? <PatchCommand content={commandText} /> : commandText}
                    </pre>
                    <div className="output-command-bar-right">
                        {workdir && <span className="output-command-dir" title={workdir}>{workdir}</span>}
                        <CopyIconButton
                            className="instrument-copy-button"
                            copiedLabel="命令已复制"
                            label="复制命令"
                            getText={() => commandText}
                        />
                    </div>
                </div>
            )}
            {!awaitingApproval && (
                <section className="output-section">
                    {model.spillPath && <SpillPathBanner sessionId={sessionId} path={model.spillPath} />}
                    {lines.length > 0 && (
                        <div className="output-section-head">
                            <span className="output-section-label">输出</span>
                            <CopyIconButton
                                className="instrument-copy-button"
                                copiedLabel="输出已复制"
                                label="复制命令输出"
                                getText={() => model.output}
                            />
                        </div>
                    )}
                    <div className="output-terminal-scroll" tabIndex={0} aria-label="命令输出">
                        {shown.length > 0
                            ? shown.map((line, index) => <div className="output-terminal-line" key={index}>{line || ' '}</div>)
                            : running
                                ? <p className="output-muted">等待工具返回输出…</p>
                                : <p className="output-muted">{model.notice || '暂无输出'}</p>}
                    </div>
                    {lines.length > shown.length && (
                        <div className="output-muted">显示 {shown.length} / {lines.length} 行 · 其余输出已折叠</div>
                    )}
                    {lines.length > PREVIEW_LINE_LIMIT && (
                        <div className="output-section-actions">
                            <button
                                type="button"
                                className="output-button"
                                aria-expanded={expanded}
                                onClick={() => setExpanded((value) => !value)}
                            >
                                {expanded ? '收起日志' : `展开全部（${lines.length} 行）`}
                            </button>
                        </div>
                    )}
                </section>
            )}
        </>
    )
}

/** 终端工具（bash / powershell）：严格区分非零退出码（正常完成）与组 D 工具系统故障，并提供完整冻结命令审批预览。 */
export const terminalTool = defineLedgerTool<TerminalToolModel>({
    names: ['bash', 'powershell'],
    label: '终端',
    icon: Terminal,
    parse: parseTerminalTool,
    shouldOpenByDefault: (model) => isOpenByDefault(model.status) || (model.exitCode !== undefined && model.exitCode !== 0),
    renderMetrics: (model) => {
        const hasNonZeroExit = model.exitCode !== undefined && model.exitCode !== 0
        const hasOutputMetric = Boolean(model.spillPath) || model.lines.length > 0
        if (!hasNonZeroExit && !hasOutputMetric) return null
        return (
            <>
                {hasNonZeroExit && <span className="act-metric-pill is-warn">退出码 {model.exitCode}</span>}
                {model.spillPath ? (
                    <span className="act-metric-pill">
                        已转存{model.outputSize !== undefined ? ` ${formatByteSize(model.outputSize)}` : ''}
                    </span>
                ) : model.lines.length > 0 && (
                    <span className="act-metric-pill">{model.lines.length} 行</span>
                )}
            </>
        )
    },
    renderBody: (model, ctx) => <TerminalToolBody model={model} sessionId={ctx.sessionId} />,
    renderFooter: (model) => {
        if (model.lines.length === 0 && model.exitCode === undefined && !model.workdir && !model.spillPath && !model.notice) {
            return null
        }
        return (
            <>
                {model.exitCode !== undefined && (
                    <span className={model.exitCode !== 0 ? 'instrument-foot-warn' : undefined}>
                        退出码 {model.exitCode}
                    </span>
                )}
                {model.lines.length > 0 && <span>{model.lines.length} 行输出</span>}
                {model.workdir && <span>工作目录 {model.workdir}</span>}
                {model.spillPath && <span>转存文件 {model.spillPath}</span>}
                {model.notice && <span>{model.notice}</span>}
            </>
        )
    },
    approval: {
        getDetails: (model) => (
            model.workdir
                ? [{ label: '起始工作目录', value: <code>{model.workdir}</code> }]
                : []
        ),
        renderPreview: (model, rawInput) => (
            <>
                <pre className="instrument approval-gate-preview" aria-label="待执行完整冻结命令">
                    <span className="output-command-prompt" aria-hidden="true">{model.prompt}</span>
                    {model.command || rawInput}
                </pre>
                <p className="approval-gate-sandbox-note">
                    安全提示：本地命令直接在宿主机环境执行，不限制路径且不提供操作系统级进程沙箱。
                </p>
            </>
        ),
    },
})
