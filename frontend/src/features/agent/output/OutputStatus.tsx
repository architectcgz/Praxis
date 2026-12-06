import { AlertTriangle, LoaderCircle } from 'lucide-react'
import { formatRunFailure, type Failure } from '../../../api'
import type { ToolStatus } from './tools/definition'

export const statusLabels: Record<ToolStatus, string> = {
    queued: '等待执行',
    awaiting_approval: '等待审核',
    running: '进行中',
    completed: '已完成',
    failed: '失败',
    timeout: '超时',
    cancelled: '已取消',
    retrying: '重试中',
    blocked: '受阻',
    info: '提示',
    unknown: '结果未确认',
}

const statusTones: Record<ToolStatus, string> = {
    queued: '',
    awaiting_approval: 'warn',
    running: 'info',
    completed: 'ok',
    failed: 'bad',
    timeout: 'warn',
    cancelled: '',
    retrying: 'warn',
    blocked: 'warn',
    info: 'info',
    unknown: 'warn',
}

/** 协作卡片、执行汇总与子代理详情共用的状态徽章。 */
export function OutputStatus({ status, label }: { status: ToolStatus; label?: string }) {
    return (
        <span className="output-chip" data-tone={statusTones[status]}>
            {status === 'running' || status === 'retrying'
                ? <LoaderCircle className="is-spinning" size={12} aria-hidden="true" />
                : <span className="output-chip-dot" aria-hidden="true" />}
            {label || statusLabels[status]}
        </span>
    )
}

/** 醒目标注 run_exited_uncommitted：任务已退出释放执行槽，但终态历史未确认落盘。 */
export function UncommittedExitBanner({ failure }: { failure: Failure }) {
    return (
        <div className="message-error-box uncommitted-exit-banner" role="alert">
            <AlertTriangle size={16} strokeWidth={1.9} aria-hidden="true" />
            <div className="uncommitted-exit-copy">
                <strong>任务已退出，但历史终态未确认落盘</strong>
                <p>{formatRunFailure(failure)} 请先检查本地磁盘与会话日志状态后再继续操作。</p>
            </div>
        </div>
    )
}
