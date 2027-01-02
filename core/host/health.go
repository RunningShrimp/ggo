package host

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

const (
	defaultProbeTimeout   = 2 * time.Second
	defaultMaxConcurrency = 8
	defaultCacheWindow    = 500 * time.Millisecond
)

// HealthReport is the sanitized external readiness snapshot ("ok" or "degraded").
type HealthReport struct {
	Status string            `json:"status"`
	Ready  bool              `json:"ready"`
	Checks map[string]string `json:"checks,omitempty"`
}

// Clone returns a copy of r with its Checks map cloned.
func (r HealthReport) Clone() HealthReport {
	return HealthReport{Status: r.Status, Ready: r.Ready, Checks: maps.Clone(r.Checks)}
}

type namedProbe struct {
	name     string
	hc       HealthChecker
	inFlight atomic.Bool
}

type healthFlight struct {
	done   chan struct{}
	report HealthReport
}

// HealthOption configures a HealthRunner.
type HealthOption func(*HealthRunner) error

// WithProbeTimeout sets the per-probe deadline.
func WithProbeTimeout(d time.Duration) HealthOption {
	set := func(r *HealthRunner) { r.probeTimeout = d }
	return contract.CheckedOption(d > 0, "host: probe timeout must be positive", set)
}

// WithMaxConcurrency sets the maximum number of concurrent readiness probes.
func WithMaxConcurrency(n int) HealthOption {
	set := func(r *HealthRunner) { r.maxConcurrency = n }
	return contract.CheckedOption(n > 0, "host: max concurrency must be positive", set)
}

// WithCacheWindow sets how long a completed HealthReport is reused.
func WithCacheWindow(d time.Duration) HealthOption {
	set := func(r *HealthRunner) { r.cacheWindow = d }
	return contract.CheckedOption(d >= 0, "host: cache window must not be negative", set)
}

// WithHealthLogger sets the logger used by HealthRunner.
func WithHealthLogger(l *slog.Logger) HealthOption {
	return contract.CheckedOption(l != nil, "host: health logger must not be nil", func(r *HealthRunner) { r.logger = l })
}

// WithHealthComponents registers HealthChecker implementations from cs.
func WithHealthComponents(cs ...Component) HealthOption {
	return func(r *HealthRunner) error {
		seen := make(map[string]bool, len(r.probes))
		for _, p := range r.probes {
			seen[p.name] = true
		}
		for _, c := range cs {
			if contract.IsNil(c) || c.Name() == "" {
				return errors.New("host: health component must be non-nil with a non-empty name")
			}
			if seen[c.Name()] {
				return errors.New("host: duplicate health component name " + c.Name())
			}
			if hc, ok := c.(HealthChecker); ok {
				seen[c.Name()] = true
				r.probes = append(r.probes, &namedProbe{name: c.Name(), hc: hc})
			}
		}
		return nil
	}
}

// HealthRunner runs bounded concurrent probes with singleflight, cache windowing,
// inner panic recovery, leak-warning timeouts, and sanitized output.
type HealthRunner struct {
	probes         []*namedProbe
	probeTimeout   time.Duration
	maxConcurrency int
	cacheWindow    time.Duration
	logger         *slog.Logger

	mu       sync.Mutex
	inflight *healthFlight
	cached   HealthReport
	cachedAt time.Time
}

// NewHealthRunner constructs a HealthRunner with validated options.
func NewHealthRunner(opts ...HealthOption) (*HealthRunner, error) {
	r := &HealthRunner{
		probeTimeout:   defaultProbeTimeout,
		maxConcurrency: defaultMaxConcurrency,
		cacheWindow:    defaultCacheWindow,
		logger:         slog.Default(),
	}
	if err := contract.ApplyOptions(r, opts, "host: nil option"); err != nil {
		return nil, err
	}
	return r, nil
}

// Check runs or coalesces readiness probes and returns a sanitized HealthReport.
// Both leader and followers honor ctx.Done() while probes finish in the background.
func (r *HealthRunner) Check(ctx context.Context) HealthReport {
	if ctx == nil || ctx.Err() != nil {
		return HealthReport{Status: "degraded"}
	}
	if len(r.probes) == 0 {
		return HealthReport{Status: "ok", Ready: true}
	}

	r.mu.Lock()
	if r.cacheWindow > 0 && !r.cachedAt.IsZero() && time.Since(r.cachedAt) < r.cacheWindow {
		rep := r.cached.Clone()
		r.mu.Unlock()
		return rep
	}
	flight := r.inflight
	if flight == nil {
		if ctx.Err() != nil {
			r.mu.Unlock()
			return HealthReport{Status: "degraded"}
		}
		flight = &healthFlight{done: make(chan struct{}), report: HealthReport{Status: "degraded"}}
		r.inflight = flight
		bgCtx := context.WithoutCancel(ctx)
		go r.runFlight(bgCtx, flight)
	}
	r.mu.Unlock()

	select {
	case <-flight.done:
		return flight.report.Clone()
	default:
	}
	select {
	case <-flight.done:
		return flight.report.Clone()
	case <-ctx.Done():
		return HealthReport{Status: "degraded"}
	}
}

func (r *HealthRunner) runFlight(bgCtx context.Context, flight *healthFlight) {
	defer func() {
		if rec := recover(); rec != nil {
			r.logger.ErrorContext(bgCtx, "health coordinator panic", "panic", rec, "stack", string(debug.Stack()))
		}
		r.mu.Lock()
		r.inflight = nil
		close(flight.done)
		r.mu.Unlock()
	}()
	report := r.executeProbes(bgCtx)
	r.mu.Lock()
	r.cached, r.cachedAt = report.Clone(), time.Now()
	flight.report = report
	r.mu.Unlock()
}

func (r *HealthRunner) executeProbes(ctx context.Context) HealthReport {
	sem := make(chan struct{}, r.maxConcurrency)
	results := make([]bool, len(r.probes))
	var wg sync.WaitGroup
	for i, p := range r.probes {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					r.logger.ErrorContext(ctx, "health probe worker panic", "component", p.name, "panic", rec)
				}
			}()
			defer func() { <-sem }()
			results[i] = r.runSingleProbe(ctx, p)
		})
	}
	wg.Wait()

	report := HealthReport{Status: "ok", Ready: true, Checks: make(map[string]string, len(r.probes))}
	for i, p := range r.probes {
		if results[i] {
			report.Checks[p.name] = "ok"
		} else {
			report.Status, report.Ready, report.Checks[p.name] = "degraded", false, "degraded"
		}
	}
	return report
}

func (r *HealthRunner) runSingleProbe(parent context.Context, p *namedProbe) bool {
	if !p.inFlight.CompareAndSwap(false, true) {
		r.logger.WarnContext(parent, "health probe still in flight; skipping duplicate call", "component", p.name)
		return false
	}
	pCtx, cancel := context.WithTimeout(parent, r.probeTimeout)
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		defer p.inFlight.Store(false)
		defer func() {
			if rec := recover(); rec != nil {
				r.logger.ErrorContext(parent, "health probe panic",
					"component", p.name, "panic", rec, "stack", string(debug.Stack()))
				done <- false
			}
		}()
		if err := p.hc.Health(pCtx); err != nil {
			r.logger.ErrorContext(parent, "health probe failed", "component", p.name, "error", err)
			done <- false
			return
		}
		done <- true
	}()

	select {
	case ok := <-done:
		return ok
	case <-pCtx.Done():
		r.logger.WarnContext(parent, "health probe timed out; goroutine may leak if it ignores cancellation",
			"component", p.name, "timeout", r.probeTimeout, "cause", pCtx.Err())
		return false
	}
}
