package modelcall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"praxis/core"
	"praxis/internal/provider"
)

var errRequestTimeout = errors.New("model request exceeded total timeout")

// RetryPolicy 定义通用模型重试的最大尝试次数、可选总超时与逐次退避阶梯（由装配层从 config.Policy 注入）。
// MaxAttempts <= 1 表示仅尝试 1 次不重试；RequestTimeout <= 0 表示沿用调用方 ctx 截止时间；
// Backoffs 为空时不等待，重试序号超出阶梯长度时沿用最后一项（如 1s -> 3s -> 5s -> 10s -> 30s -> 30s -> 30s）。
type RetryPolicy struct {
	MaxAttempts    int
	RequestTimeout time.Duration
	Backoffs       []time.Duration
}

// Retry 按策略驱动单次模型尝试闭包，仅对可重试瞬态故障按阶梯退避重试，并跨全部尝试累加用量与次数。
// 任何路径返回时，Response 均保真末次尝试的部分产出与跨尝试累计的 Attempts 和 TotalUsage。
func Retry(
	ctx context.Context,
	policy RetryPolicy,
	attempt func(ctx context.Context, retryCount int) (Response, error),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, classifyContextError(err)
	}

	maxAttempts := max(1, policy.MaxAttempts)
	timeoutCtx := ctx
	if policy.RequestTimeout > 0 {
		var cancel context.CancelFunc
		timeoutCtx, cancel = context.WithTimeoutCause(ctx, policy.RequestTimeout, errRequestTimeout)
		defer cancel()
	}

	var (
		lastResp      Response
		lastErr       error
		totalAttempts int
		totalUsage    core.UsageTotals
	)

	finalize := func(err error) (Response, error) {
		lastResp.Attempts = totalAttempts
		lastResp.TotalUsage = totalUsage
		return lastResp, err
	}

	for retryCount := 0; ; retryCount++ {
		if ctx.Err() != nil {
			return finalize(classifyContextError(ctx.Err()))
		}
		if errors.Is(context.Cause(timeoutCtx), errRequestTimeout) {
			return finalize(requestTimeoutError(policy.RequestTimeout, lastErr))
		}

		resp, err := attempt(timeoutCtx, retryCount)
		lastResp = resp
		lastErr = err
		totalAttempts += attemptCountOf(resp, err)
		addAttemptUsage(&totalUsage, resp)

		if err == nil {
			return finalize(nil)
		}
		if isTerminalError(err) {
			return finalize(err)
		}
		if ctx.Err() != nil {
			return finalize(classifyContextError(ctx.Err()))
		}
		if errors.Is(context.Cause(timeoutCtx), errRequestTimeout) {
			return finalize(requestTimeoutError(policy.RequestTimeout, err))
		}
		if !isRetryableError(err) || retryCount >= maxAttempts-1 {
			return finalize(normalizeProviderError(err))
		}

		delay := retryBackoff(policy.Backoffs, retryCount)
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-timeoutCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return finalize(classifyContextError(ctx.Err()))
			}
			return finalize(requestTimeoutError(policy.RequestTimeout, err))
		case <-timer.C:
		}
	}
}

func attemptCountOf(resp Response, err error) int {
	if resp.Attempts > 0 {
		return resp.Attempts
	}
	// 发起请求前已被 Hook 拦截或外层取消时，resp 为零值且未实际请求模型，不计入尝试次数。
	if err == nil || resp.Usage.Reported() || resp.TotalUsage.ReportedRequests > 0 {
		return 1
	}
	return 0
}

func addAttemptUsage(totals *core.UsageTotals, resp Response) {
	if resp.TotalUsage.ReportedRequests > 0 {
		totals.AddTotals(resp.TotalUsage)
		return
	}
	totals.Add(resp.Usage)
}

func isTerminalError(err error) bool {
	switch core.CodeOf(err) {
	case core.ErrConfigurationInvalid,
		core.ErrExecutionContractError,
		core.ErrContractError,
		core.ErrInternal,
		core.ErrExecutionStorageError,
		core.ErrStorageError,
		core.ErrExecutionResourceLimit:
		return true
	default:
		return false
	}
}

func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return provider.IsRetryable(err) ||
		(core.CodeOf(err) == core.ErrExecutionProviderError && errors.Is(err, io.ErrUnexpectedEOF))
}

func classifyContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrExecutionTimeout, nil, err)
	}
	return err
}

func requestTimeoutError(limit time.Duration, cause error) error {
	var wrapped error
	switch {
	case cause == nil:
		wrapped = fmt.Errorf("model request exceeded %s: %w", limit, context.DeadlineExceeded)
	case errors.Is(cause, context.DeadlineExceeded):
		wrapped = fmt.Errorf("model request exceeded %s: %w", limit, cause)
	default:
		wrapped = fmt.Errorf("model request exceeded %s: %w: %w", limit, context.DeadlineExceeded, cause)
	}
	return core.NewError(core.ErrExecutionTimeout, nil, wrapped)
}

func normalizeProviderError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if core.CodeOf(err) == core.ErrExecutionTimeout {
			return err
		}
		return core.NewError(core.ErrExecutionTimeout, nil, err)
	}
	if core.CodeOf(err) != "" {
		return err
	}
	return core.NewError(core.ErrExecutionProviderError, nil, err)
}

func retryBackoff(backoffs []time.Duration, retryCount int) time.Duration {
	if len(backoffs) == 0 {
		return 0
	}
	delay := backoffs[min(retryCount, len(backoffs)-1)]
	if delay <= 0 {
		return 0
	}
	return delay
}
