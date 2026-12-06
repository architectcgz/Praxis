import { AppError, type ErrorCode } from '../api'

export function isAppError(error: unknown): error is AppError {
    return error instanceof AppError
}

export function hasErrorCode(error: unknown, code: ErrorCode): boolean {
    return isAppError(error) && error.code === code
}

/** 将任意未知异常安全归一为 AppError，绝不透传底层未脱敏错误文本。 */
export function toAppError(error: unknown): AppError {
    if (error instanceof AppError) {
        return error
    }
    return new AppError('generic.internal_error')
}

export function readableError(error: unknown): string {
    return toAppError(error).message
}
