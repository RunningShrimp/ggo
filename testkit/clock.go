package testkit

import (
	"sync"
	"time"
)

// Clock 提供可注入的确定性时间源，供订单超时、Token 过期、
// 限流窗口等逻辑 100% 确定性可测，消灭 time.Sleep 导致的 Flaky Test
// （docs/design/03 §1.2）。
type Clock interface {
	Now() time.Time
}

// FakeClock 手动推进的可控时钟；并发安全。
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock 以 t0 为起点的可控时钟。
func NewFakeClock(t0 time.Time) *FakeClock {
	return &FakeClock{now: t0}
}

// Now 实现 Clock。
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance 手动推进时钟（测试内显式调用，替代真实时间流逝）。
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Set 直接设置当前时间（支持回拨场景测试）。
func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// 实现编译期断言。
var _ Clock = (*FakeClock)(nil)

// WithRollbackTx 的占位契约由 kit/data 提供（本包不引入数据库依赖）。
// 见 docs/design/03 §1.2：事务回滚沙箱注入 *sql.Tx 于 TxManager 上下文。
