package resilience

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

// ErrCircuitOpen is returned when the circuit breaker rejects a call while open
// or when all half-open probe slots are occupied.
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

type stateTransition struct {
	from string
	to   string
}

// BreakerOption configures a CircuitBreaker.
type BreakerOption func(*CircuitBreaker) error

// WithBreakerName sets the breaker name passed to logs and state-change callbacks.
func WithBreakerName(v string) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.name = v })
}

// WithFailureThreshold sets the consecutive failure count that trips the breaker.
func WithFailureThreshold(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: failThreshold < 1", func(b *CircuitBreaker) { b.failThreshold = n })
}

// WithWindowSize sets the rolling outcome window size for failure-rate tripping.
func WithWindowSize(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: windowSize < 1", func(b *CircuitBreaker) { b.windowSize = n })
}

// WithMinRequests sets the minimum recorded calls before failure-rate tripping evaluates.
func WithMinRequests(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: minRequests < 1", func(b *CircuitBreaker) { b.minRequests = n })
}

// WithProbeLimit sets the maximum concurrent probes allowed in the half-open state.
func WithProbeLimit(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: probeLimit < 1", func(b *CircuitBreaker) { b.probeLimit = n })
}

// WithProbeSuccesses sets the consecutive successful probes required to close the breaker.
func WithProbeSuccesses(n int) BreakerOption {
	return contract.CheckedOption(n >= 1, "resilience: probeSuccesses < 1", func(b *CircuitBreaker) { b.probeOKNeed = n })
}

// WithFailureRate sets the rolling-window failure ratio in (0, 1] that trips the breaker.
func WithFailureRate(r float64) BreakerOption {
	ok := r > 0 && r <= 1
	return contract.CheckedOption(ok, "resilience: failRate invalid", func(b *CircuitBreaker) { b.failRate = r })
}

// WithOpenTimeout sets how long the breaker stays open before entering half-open.
func WithOpenTimeout(d time.Duration) BreakerOption {
	return contract.CheckedOption(d > 0, "resilience: openTimeout <= 0", func(b *CircuitBreaker) { b.openTimeout = d })
}

// WithIsFailure customizes which non-nil errors count as breaker failures.
func WithIsFailure(fn func(error) bool) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.isFailure = fn })
}

// WithOnStateChange registers a serialized callback notified in transition order.
func WithOnStateChange(fn func(name, from, to string)) BreakerOption {
	return contract.CheckedOption(true, "", func(b *CircuitBreaker) { b.onChange = fn })
}

// CircuitBreaker guards calls against cascading downstream failures using
// consecutive-failure and rolling-window failure-rate thresholds.
type CircuitBreaker struct {
	name          string
	failThreshold int
	windowSize    int
	minRequests   int
	failRate      float64
	openTimeout   time.Duration
	probeLimit    int
	probeOKNeed   int
	isFailure     func(error) bool
	onChange      func(string, string, string)

	mu       sync.Mutex
	state    bState
	gen      uint64
	consec   int
	probes   int
	probeOK  int
	pos      int
	cnt      int
	fails    int
	openedAt time.Time
	ring     []bool
	pending  []stateTransition

	notifyMu sync.Mutex
}

// NewCircuitBreaker constructs a validated CircuitBreaker.
// When WithFailureRate is set without WithMinRequests, minRequests defaults to windowSize.
func NewCircuitBreaker(opts ...BreakerOption) (*CircuitBreaker, error) {
	b := &CircuitBreaker{
		failThreshold: 5,
		openTimeout:   10 * time.Second,
		probeLimit:    1,
		probeOKNeed:   1,
	}
	if err := contract.ApplyOptions(b, opts, "resilience: nil option"); err != nil {
		return nil, err
	}
	if b.failRate > 0 && b.windowSize == 0 || b.windowSize > 0 && b.minRequests > b.windowSize {
		return nil, errors.New("resilience: invalid failure rate window configuration")
	}
	if b.failRate > 0 && b.minRequests == 0 {
		b.minRequests = b.windowSize
	}
	b.ring = make([]bool, b.windowSize)
	return b, nil
}

// State returns the current breaker state ("closed", "open", or "half_open").
func (b *CircuitBreaker) State() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.String()
}

// Execute invokes fn when the breaker permits traffic and records its outcome.
func (b *CircuitBreaker) Execute(ctx context.Context, fn func(context.Context) error) error {
	if ctx == nil || fn == nil {
		return errors.New("resilience: nil context or callback")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	enteredHalfOpen := false
	if b.state == sOpen {
		if time.Since(b.openedAt) < b.openTimeout {
			b.mu.Unlock()
			return ErrCircuitOpen
		}
		b.shiftLocked(sHalfOpen)
		enteredHalfOpen = true
	}
	probe := b.state == sHalfOpen
	if probe {
		if b.probes >= b.probeLimit {
			b.mu.Unlock()
			if enteredHalfOpen {
				b.flushNotifications()
			}
			return ErrCircuitOpen
		}
		b.probes++
	}
	gen := b.gen
	b.mu.Unlock()

	failed := true
	canceled := false
	defer func() {
		if canceled {
			b.releaseProbe(gen, probe)
			return
		}
		if b.record(gen, probe, failed) {
			b.flushNotifications()
		}
	}()
	if enteredHalfOpen {
		b.flushNotifications()
	}
	err := fn(ctx)
	if b.isFailure == nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
		canceled = true
		failed = false
		return err
	}
	failed = err != nil && (b.isFailure == nil || b.isFailure(err))
	return err
}

func (b *CircuitBreaker) releaseProbe(gen uint64, probe bool) {
	if !probe {
		return
	}
	b.mu.Lock()
	if gen == b.gen && b.probes > 0 {
		b.probes--
	}
	b.mu.Unlock()
}

func (b *CircuitBreaker) flushNotifications() {
	if b.onChange == nil {
		return
	}
	b.notifyMu.Lock()
	defer b.notifyMu.Unlock()
	for {
		b.mu.Lock()
		if len(b.pending) == 0 {
			b.mu.Unlock()
			return
		}
		batch := b.pending
		b.pending = nil
		b.mu.Unlock()
		for _, tr := range batch {
			b.invokeOnChange(tr.from, tr.to)
		}
	}
}

func (b *CircuitBreaker) invokeOnChange(from, to string) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("resilience: breaker onChange panic", "name", b.name, "panic", p)
		}
	}()
	b.onChange(b.name, from, to)
}

func (b *CircuitBreaker) record(gen uint64, probe, failed bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.gen {
		return false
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
		b.ring[b.pos] = failed
		b.pos = (b.pos + 1) % len(b.ring)
		if failed {
			b.fails++
		}
	}
	if failed {
		b.consec++
		rateTrip := len(b.ring) > 0 &&
			b.failRate > 0 &&
			b.cnt >= b.minRequests &&
			float64(b.fails)/float64(b.cnt) >= b.failRate
		if probe || b.consec >= b.failThreshold || rateTrip {
			b.shiftLocked(sOpen)
			return true
		}
		return false
	}
	b.consec = 0
	if probe {
		b.probeOK++
		if b.probeOK >= b.probeOKNeed {
			b.shiftLocked(sClosed)
			return true
		}
	}
	return false
}

func (b *CircuitBreaker) shiftLocked(next bState) {
	prev := b.state
	b.state = next
	b.gen++
	b.consec = 0
	b.probes = 0
	b.probeOK = 0
	b.cnt = 0
	b.fails = 0
	b.pos = 0
	if next == sOpen {
		b.openedAt = time.Now()
	}
	if b.onChange != nil && prev != next {
		b.pending = append(b.pending, stateTransition{from: prev.String(), to: next.String()})
	}
}
