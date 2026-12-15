package modelcall

import (
	"context"
	"errors"
	"fmt"
	"time"

	"praxis/core"
	"praxis/internal/provider"
)

var errRequestTimeout = errors.New("model request exceeded total timeout")

// RetryPolicy 定义通用模型重试的最大尝试次数、可选总超时与逐次退避阶梯。
// RequestTimeout <= 0 表示沿用调用方 ctx 截止时间；重试序号超出阶梯长度时沿用 Backoffs 最后一项。
type RetryPolicy struct {
	MaxAttempts    int
	RequestTimeout time.Duration
	Backoffs       []time.Duration
}

// Retry 按策略驱动单次模型尝试闭包，仅对可重试瞬态故障按阶梯退避重试，并跨全部尝试累加用量与次数。
// 外层调用方 ctx.Err() 原样透传交由生命周期边界转码；仅当本层派生的 RequestTimeout 超时时就地收敛为
// ErrExecutionTimeout 并隔离内部 DeadlineExceeded。任何路径返回时，Response 均保真末次尝试的部分产出与累计统计。
func Retry(
	ctx context.Context,
	policy RetryPolicy,
	attempt func(ctx context.Context, retryCount int) (Response, error),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	timeoutCtx := ctx
	if policy.RequestTimeout > 0 {
		var cancel context.CancelFunc
		timeoutCtx, cancel = context.WithTimeoutCause(ctx, policy.RequestTimeout, errRequestTimeout)
		defer cancel()
	}

	var (
		lastResp      Response
		totalAttempts int
		totalUsage    core.UsageTotals
	)

	finalize := func(err error) (Response, error) {
		lastResp.Attempts = totalAttempts
		lastResp.TotalUsage = totalUsage
		return lastResp, err
	}

	for retryCount := 0; ; retryCount++ {
		resp, err := attempt(timeoutCtx, retryCount)
		lastResp = resp
		totalAttempts += resp.Attempts
		totalUsage.AddTotals(resp.TotalUsage)

		if err == nil {
			return finalize(nil)
		}
		// 仅持久化主错压过取消与超时，其余失败一律优先响应外层取消与总超时。
		if core.CodeOf(err) == core.ErrExecutionStorageError {
			return finalize(err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return finalize(ctxErr)
		}
		if errors.Is(context.Cause(timeoutCtx), errRequestTimeout) {
			return finalize(requestTimeoutError(policy.RequestTimeout, err))
		}
		if !provider.IsRetryable(err) || retryCount >= policy.MaxAttempts-1 {
			return finalize(err)
		}

		var delay time.Duration
		if len(policy.Backoffs) > 0 {
			delay = policy.Backoffs[min(retryCount, len(policy.Backoffs)-1)]
		}
		timer := time.NewTimer(delay)
		select {
		case <-timeoutCtx.Done():
			timer.Stop()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return finalize(ctxErr)
			}
			return finalize(requestTimeoutError(policy.RequestTimeout, err))
		case <-timer.C:
			if ctxErr := ctx.Err(); ctxErr != nil {
				return finalize(ctxErr)
			}
			if errors.Is(context.Cause(timeoutCtx), errRequestTimeout) {
				return finalize(requestTimeoutError(policy.RequestTimeout, err))
			}
		}
	}
}

func requestTimeoutError(limit time.Duration, lastErr error) error {
	var wrapped error
	if lastErr == nil {
		wrapped = fmt.Errorf("model request exceeded %s: %w", limit, errRequestTimeout)
	} else {
		wrapped = fmt.Errorf("model request exceeded %s: %w (last error: %v)", limit, errRequestTimeout, lastErr)
	}
	return core.NewError(core.ErrExecutionTimeout, nil, wrapped)
}
