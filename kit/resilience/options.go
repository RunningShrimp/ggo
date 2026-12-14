package resilience

import (
	"time"
)

// BreakerOption 定制 BreakerConfig。
type BreakerOption func(*BreakerConfig)

// WithName 设置熔断器名（日志与诊断用）。
func WithName(name string) BreakerOption { return func(c *BreakerConfig) { c.Name = name } }

// WithFailureThreshold 设置 Closed 态连续失败阈值。
func WithFailureThreshold(n int) BreakerOption {
	return func(c *BreakerConfig) { c.FailureThreshold = n }
}

// WithOpenTimeout 设置 Open 态冷却时长。
func WithOpenTimeout(d time.Duration) BreakerOption {
	return func(c *BreakerConfig) { c.OpenTimeout = d }
}

// WithProbeLimit 设置 Half-Open 态最大并发探测数。
func WithProbeLimit(n int) BreakerOption { return func(c *BreakerConfig) { c.ProbeLimit = n } }

// WithProbeSuccesses 设置回 Closed 所需探测成功数。
func WithProbeSuccesses(n int) BreakerOption { return func(c *BreakerConfig) { c.ProbeSuccesses = n } }

// WithIsFailure 自定义失败判定。
func WithIsFailure(f func(error) bool) BreakerOption {
	return func(c *BreakerConfig) { c.IsFailure = f }
}
