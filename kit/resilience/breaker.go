package resilience

import (
	"fmt"
	"sync"
	"time"
)

// breakerState 是三态熔断器的状态（docs/design/02 §3.2）：
//
//	Closed ──连续失败 >= 阈值──▶ Open ──冷却到期──▶ Half-Open
//	  ▲                                          │
//	  └────探测成功 >= N──────────────────────────┘
//	                                    探测失败 ──▶ Open
type breakerState uint8

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

// String 返回状态可读名（日志与指标用）。
func (s breakerState) String() string {
	switch s {
	case breakerClosed:
		return "closed"
	case breakerOpen:
		return "open"
	case breakerHalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

// BreakerConfig 是熔断器构造配置。
type BreakerConfig struct {
	// Name 用于日志与诊断（可选）。
	Name string
	// FailureThreshold 是 Closed 态连续失败达到该值即进入 Open。
	FailureThreshold int
	// OpenTimeout 是 Open 态冷却时长；到期后下一次请求进入 Half-Open。
	OpenTimeout time.Duration
	// ProbeLimit 是 Half-Open 态同时放行的最大探测请求数。
	ProbeLimit int
	// ProbeSuccesses 是 Half-Open 态探测成功达到该值回到 Closed（缺省 1）。
	ProbeSuccesses int
	// IsFailure 判断 Execute 的错误是否计为失败；nil 表示所有非 nil 错误均计失败。
	IsFailure func(error) bool
}

// CircuitBreaker 是三态熔断器，用于保护对外 HTTP / RPC / 非关键缓存调用。
// 零值不可用；必须经 NewCircuitBreaker 构造。
type CircuitBreaker struct {
	cfg BreakerConfig

	mu          sync.Mutex
	state       breakerState
	consecFails int // Closed 态连续失败计数
	probes      int // Half-Open 放行中的探测数
	probeOK     int // Half-Open 累计探测成功
	openedAt    time.Time
}

// NewCircuitBreaker 构造期校验：阈值/冷却/探测上限必须为正。
func NewCircuitBreaker(opts ...BreakerOption) (*CircuitBreaker, error) {
	var cfg BreakerConfig
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.FailureThreshold < 1 {
		return nil, fmt.Errorf("resilience: breaker %q FailureThreshold must be >= 1, got %d", cfg.Name, cfg.FailureThreshold)
	}
	if cfg.OpenTimeout <= 0 {
		return nil, fmt.Errorf("resilience: breaker %q OpenTimeout must be > 0, got %s", cfg.Name, cfg.OpenTimeout)
	}
	if cfg.ProbeLimit < 1 {
		return nil, fmt.Errorf("resilience: breaker %q ProbeLimit must be >= 1, got %d", cfg.Name, cfg.ProbeLimit)
	}
	if cfg.ProbeSuccesses <= 0 {
		cfg.ProbeSuccesses = 1
	}
	return &CircuitBreaker{cfg: cfg, state: breakerClosed}, nil
}

// State 返回当前状态（诊断/指标用）。
func (b *CircuitBreaker) State() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.String()
}

// Execute 在熔断保护下执行 fn：
//   - Closed：放行；连续失败达阈值转 Open；
//   - Open：未到冷却期立即返回 ErrCircuitOpen；到期则转为 Half-Open 并放行本次探测；
//   - Half-Open：在 ProbeLimit 内放行探测；成功累计达 ProbeSuccesses 回 Closed，
//     任一探测失败立即回 Open。
func (b *CircuitBreaker) Execute(fn func() error) error {
	b.mu.Lock()
	now := time.Now()
	switch b.state {
	case breakerOpen:
		if now.Sub(b.openedAt) < b.cfg.OpenTimeout {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.state = breakerHalfOpen
		b.probes = 0
		b.probeOK = 0
		fallthrough
	case breakerHalfOpen:
		if b.probes >= b.cfg.ProbeLimit {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.probes++
		b.mu.Unlock()

		err := fn()

		b.mu.Lock()
		b.probes--
		if err != nil && b.isFailure(err) {
			// 任一探测失败：立即回 Open，重新计时。
			b.tripOpen(now)
		} else {
			b.probeOK++
			if b.probeOK >= b.cfg.ProbeSuccesses {
				b.state = breakerClosed
				b.consecFails = 0
			}
		}
		b.mu.Unlock()
		return err
	default: // Closed
		b.mu.Unlock()
	}

	err := fn()

	b.mu.Lock()
	if err != nil && b.isFailure(err) {
		b.consecFails++
		if b.consecFails >= b.cfg.FailureThreshold {
			b.tripOpen(time.Now())
		}
	} else {
		b.consecFails = 0
	}
	b.mu.Unlock()
	return err
}

// tripOpen 转入 Open（调用方须已持锁）。
func (b *CircuitBreaker) tripOpen(now time.Time) {
	b.state = breakerOpen
	b.openedAt = now
	b.consecFails = 0
	b.probes = 0
	b.probeOK = 0
}

func (b *CircuitBreaker) isFailure(err error) bool {
	if err == nil {
		return false
	}
	if b.cfg.IsFailure == nil {
		return true
	}
	return b.cfg.IsFailure(err)
}
