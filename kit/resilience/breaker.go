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
	// IsFailure 在锁外判断错误是否计为失败，须支持并发调用。nil 表示所有错误均计失败。
	IsFailure func(error) bool
}

// CircuitBreaker 是三态熔断器，用于保护对外 HTTP / RPC / 非关键缓存调用。
// 零值不可用；必须经 NewCircuitBreaker 构造。
type CircuitBreaker struct {
	cfg BreakerConfig

	mu          sync.Mutex
	state       breakerState
	generation  uint64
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
//     任一探测失败立即回 Open。状态切换后，旧请求的结果不再影响新状态。
func (b *CircuitBreaker) Execute(fn func() error) error {
	b.mu.Lock()
	if b.state == breakerOpen {
		if time.Since(b.openedAt) < b.cfg.OpenTimeout {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.transition(breakerHalfOpen)
	}
	probe := b.state == breakerHalfOpen
	if probe {
		if b.probes >= b.cfg.ProbeLimit {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.probes++
	}
	generation := b.generation
	b.mu.Unlock()

	// 用户回调在锁外执行。panic 仍向上传播，同时按失败归还探测名额。
	failed := true
	defer func() { b.record(generation, probe, failed) }()
	err := fn()
	failed = err != nil && (b.cfg.IsFailure == nil || b.cfg.IsFailure(err))
	return err
}

func (b *CircuitBreaker) record(generation uint64, probe, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.probes--
	}
	if generation != b.generation {
		return
	}
	if failed {
		b.consecFails++
		if probe || b.consecFails >= b.cfg.FailureThreshold {
			b.transition(breakerOpen)
		}
		return
	}
	b.consecFails = 0
	if probe {
		b.probeOK++
		if b.probeOK >= b.cfg.ProbeSuccesses {
			b.transition(breakerClosed)
		}
	}
}

// transition 在锁内开启新一轮。旧探测仍占用并发名额，直到各自返回。
func (b *CircuitBreaker) transition(state breakerState) {
	b.state = state
	b.generation++
	b.consecFails = 0
	b.probeOK = 0
	if state == breakerOpen {
		b.openedAt = time.Now()
	}
}
