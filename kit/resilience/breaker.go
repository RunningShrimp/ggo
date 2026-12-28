package resilience

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

var ErrCircuitOpen = errors.New("resilience: circuit breaker is open")

type bState uint8

const (
	sClosed bState = iota
	sOpen
	sHalfOpen
)

func (s bState) String() string {
	return [...]string{sClosed: "closed", sOpen: "open", sHalfOpen: "half_open"}[s]
}

type BreakerOption func(*CircuitBreaker) error

func WithBreakerName(v string) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.name = v })
}
func WithFailureThreshold(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: failThreshold < 1", func(b *CircuitBreaker) { b.failThreshold = n })
}
func WithWindowSize(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: windowSize < 1", func(b *CircuitBreaker) { b.windowSize = n })
}
func WithMinRequests(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: minRequests < 1", func(b *CircuitBreaker) { b.minRequests = n })
}
func WithProbeLimit(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: probeLimit < 1", func(b *CircuitBreaker) { b.probeLimit = n })
}
func WithProbeSuccesses(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: probeSuccesses < 1", func(b *CircuitBreaker) { b.probeOKNeed = n })
}
func WithFailureRate(r float64) BreakerOption {
	return contract.CheckedOption(r > 0 && r <= 1, "resilience: failRate invalid", func(b *CircuitBreaker) { b.failRate = r })
}
func WithOpenTimeout(d time.Duration) BreakerOption {
	return contract.CheckedOption(d > 0, "resilience: openTimeout <= 0", func(b *CircuitBreaker) { b.openTimeout = d })
}
func WithIsFailure(fn func(error) bool) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.isFailure = fn })
}
func WithOnStateChange(fn func(name, from, to string)) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.onChange = fn })
}

type CircuitBreaker struct {
	name                                     string
	failThreshold, windowSize, minRequests   int
	failRate                                 float64
	openTimeout                              time.Duration
	probeLimit, probeOKNeed                  int
	isFailure                                func(error) bool
	onChange                                 func(string, string, string)
	mu                                       sync.Mutex
	state                                    bState
	gen                                      uint64
	consec, probes, probeOK, pos, cnt, fails int
	openedAt                                 time.Time
	ring                                     []bool
}

func NewCircuitBreaker(opts ...BreakerOption) (*CircuitBreaker, error) {
	b := &CircuitBreaker{failThreshold: 5, openTimeout: 10 * time.Second, probeLimit: 1, probeOKNeed: 1}
	if err := contract.ApplyOptions(b, opts, "resilience: nil option"); err != nil {
		return nil, err
	}
	if b.failRate > 0 && b.windowSize == 0 || b.windowSize > 0 && b.minRequests > b.windowSize {
		return nil, errors.New("resilience: invalid failure rate window configuration")
	}
	b.ring = make([]bool, b.windowSize)
	return b, nil
}

func (b *CircuitBreaker) State() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.String()
}

func (b *CircuitBreaker) Execute(ctx context.Context, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	var from, to string
	if b.state == sOpen {
		if time.Since(b.openedAt) < b.openTimeout {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		from, to = b.shiftLocked(sHalfOpen)
	}
	probe := b.state == sHalfOpen
	if probe {
		if b.probes >= b.probeLimit {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.probes++
	}
	gen := b.gen
	b.mu.Unlock()
	failed := true
	defer func() { b.notify(b.record(gen, probe, failed)) }()
	b.notify(from, to)
	err := fn(ctx)
	failed = err != nil && (b.isFailure == nil || b.isFailure(err))
	return err
}

func (b *CircuitBreaker) notify(from, to string) {
	if from == "" || b.onChange == nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("resilience: breaker onChange panic", "name", b.name, "panic", p)
		}
	}()
	b.onChange(b.name, from, to)
}

func (b *CircuitBreaker) record(gen uint64, probe, failed bool) (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.gen {
		return "", ""
	}
	if probe && b.probes > 0 {
		b.probes--
	}
	if len(b.ring) > 0 {
		if b.cnt == len(b.ring) && b.ring[b.pos] {
			b.fails--
		} else if b.cnt < len(b.ring) {
			b.cnt++
		}
		b.ring[b.pos], b.pos = failed, (b.pos+1)%len(b.ring)
		if failed {
			b.fails++
		}
	}
	if failed {
		b.consec++
		rateTrip := len(b.ring) > 0 && b.failRate > 0 && b.cnt >= b.minRequests && float64(b.fails)/float64(b.cnt) >= b.failRate
		if probe || b.consec >= b.failThreshold || rateTrip {
			return b.shiftLocked(sOpen)
		}
		return "", ""
	}
	b.consec = 0
	if probe {
		if b.probeOK++; b.probeOK >= b.probeOKNeed {
			return b.shiftLocked(sClosed)
		}
	}
	return "", ""
}

func (b *CircuitBreaker) shiftLocked(next bState) (string, string) {
	prev := b.state
	b.state, b.gen, b.consec, b.probes, b.probeOK, b.cnt, b.fails, b.pos = next, b.gen+1, 0, 0, 0, 0, 0, 0
	if next == sOpen {
		b.openedAt = time.Now()
	}
	return prev.String(), next.String()
}
