package resilience

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

// RetryConfig 描述 Context 感知重试（docs/design/02 §3.3）。
type RetryConfig struct {
	// MaxAttempts 是总尝试次数（含首次），必须 >= 1；1 表示不重试。
	MaxAttempts int
	// BaseDelay 是首次重试的基础退避；MaxDelay 是退避上限（Full Jitter 在
	// [0, min(MaxDelay, BaseDelay*2^attempt)] 内均匀取值，防惊群）。
	BaseDelay time.Duration
	MaxDelay  time.Duration
	// IsRetryable 判断错误是否可重试；nil 表示所有错误可重试。
	IsRetryable func(error) bool
	// Idempotent 显式声明操作幂等——非幂等操作禁止重试，构造期报错。
	Idempotent bool
}

// Retry 以指数退避 + Full Jitter 重试 fn，直到成功、次数用尽、错误不可重试
// 或 ctx 取消。等待一律通过 select 监听 ctx.Done 与 timer.C，取消信号毫秒级
// 生效，且每次 defer timer.Stop 防泄漏。
func Retry(ctx context.Context, cfg RetryConfig, fn func(ctx context.Context, attempt int) error) error {
	if ctx == nil {
		return fmt.Errorf("resilience: Retry requires a non-nil context")
	}
	if cfg.MaxAttempts < 1 {
		return fmt.Errorf("resilience: Retry MaxAttempts must be >= 1, got %d", cfg.MaxAttempts)
	}
	if !cfg.Idempotent {
		return fmt.Errorf("resilience: retry requires Idempotent=true declaration (docs/design/02 §3.3)")
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = 50 * time.Millisecond
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = 2 * time.Second
	}
	if cfg.MaxDelay < cfg.BaseDelay {
		cfg.MaxDelay = cfg.BaseDelay
	}

	var lastErr error
	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = err
		if attempt == cfg.MaxAttempts {
			break
		}
		if cfg.IsRetryable != nil && !cfg.IsRetryable(err) {
			return err
		}

		// 指数退避 + Full Jitter：delay ∈ [0, cap)，cap 随尝试翻倍直至 MaxDelay。
		cap := cfg.BaseDelay << uint(attempt-1)
		if cap > cfg.MaxDelay {
			cap = cfg.MaxDelay
		}
		delay := time.Duration(rand.Int64N(int64(cap)))

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
			timer.Stop()
		}
	}
	return lastErr
}
