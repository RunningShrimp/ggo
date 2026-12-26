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
	// [0, min(MaxDelay, BaseDelay*2^(attempt-1))) 内均匀取值，防惊群）。
	BaseDelay time.Duration
	MaxDelay  time.Duration
	// IsRetryable 判断错误是否可重试；nil 表示所有错误可重试。
	IsRetryable func(error) bool
	// Idempotent 显式声明操作幂等——非幂等操作禁止重试，构造期报错。
	Idempotent bool
}

// Retry 以指数退避 + Full Jitter 重试 fn，直到成功、次数用尽、错误不可重试
// 或 ctx 取消。每次尝试前检查取消，退避等待也可被取消。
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
	limit := min(cfg.BaseDelay, cfg.MaxDelay)
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == cfg.MaxAttempts || (cfg.IsRetryable != nil && !cfg.IsRetryable(err)) {
			return err
		}

		timer := time.NewTimer(time.Duration(rand.Int64N(int64(limit))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		// 翻倍前先限制增量，避免 time.Duration 溢出。
		limit += min(limit, cfg.MaxDelay-limit)
	}
}
