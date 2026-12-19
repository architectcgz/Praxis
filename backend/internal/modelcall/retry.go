package modelcall

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"praxis/core"
	"praxis/internal/provider"
)

var errRequestTimeout = errors.New("model request exceeded total timeout")

// RetryPolicy 定义模型调用重试的最大尝试次数、可选总超时与基础退避阶梯。
// 每次退避自动叠加 ±20% 随机抖动，并尊重上游 Retry-After 响应头（钳位至 <= 60s）。
type RetryPolicy struct {
	MaxAttempts    int
	RequestTimeout time.Duration
	Backoffs       []time.Duration
}

// Retry 驱动单次模型请求闭包，仅对未产生可见流式增量的可重试瞬态故障执行退避重试。
// 一旦流式回调已向用户输出文本/思考/工具增量，立即禁止静默重试以防止内容重复或错乱。
func Retry(
	ctx context.Context,
	policy RetryPolicy,
	attempt func(ctx context.Context, retryCount int) (Response, error),
) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, wrapAppError(err)
	}

	maxAttempts := max(policy.MaxAttempts, 1)
	timeoutCtx := ctx
	if policy.RequestTimeout > 0 {
		var cancel context.CancelFunc
		timeoutCtx, cancel = context.WithTimeoutCause(ctx, policy.RequestTimeout, errRequestTimeout)
		defer cancel()
	}

	var (
		lastResp      Response
		totalAttempts int
		totalUsage    core.Usage
	)

	finalize := func(err error) (Response, error) {
		lastResp.Attempts = totalAttempts
		lastResp.TotalUsage = totalUsage
		return lastResp, wrapAppError(err)
	}

	for retryCount := 0; ; retryCount++ {
		resp, err := attempt(timeoutCtx, retryCount)
		lastResp = resp
		totalAttempts += max(resp.Attempts, 1)
		totalUsage = totalUsage.Add(resp.TotalUsage)

		if err == nil {
			return finalize(nil)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return finalize(ctxErr)
		}
		if errors.Is(context.Cause(timeoutCtx), errRequestTimeout) {
			return finalize(requestTimeoutError(policy.RequestTimeout, err))
		}
		// 一旦流式响应已向调用方发出用户可见增量，严禁静默重试。
		if resp.EmittedVisibleDelta {
			return finalize(err)
		}
		if !provider.IsRetryable(err) || retryCount >= maxAttempts-1 {
			return finalize(err)
		}

		delay := computeRetryDelay(policy.Backoffs, retryCount, err)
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

func computeRetryDelay(backoffs []time.Duration, retryCount int, err error) time.Duration {
	var base time.Duration
	if len(backoffs) > 0 {
		base = backoffs[min(retryCount, len(backoffs)-1)]
	}
	delay := applyJitter(base)
	if retryAfter := provider.RetryAfterOf(err); retryAfter > delay {
		delay = min(retryAfter, provider.MaxRetryAfterDelay)
	}
	return delay
}

// applyJitter 为基础退避时长叠加 ±20% 均匀随机抖动，缓解并发重试雪崩。
func applyJitter(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(base) * factor)
}

func requestTimeoutError(limit time.Duration, lastErr error) error {
	var wrapped error
	if lastErr == nil {
		wrapped = fmt.Errorf("model request exceeded %s: %w", limit, errRequestTimeout)
	} else {
		wrapped = fmt.Errorf(
			"model request exceeded %s: %w (last error: %v)",
			limit,
			errRequestTimeout,
			lastErr,
		)
	}
	return core.NewError(core.ErrTimeout, "模型请求总耗时超时，请稍后重试。", wrapped)
}
