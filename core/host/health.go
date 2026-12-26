package host

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"runtime/debug"
	"sync"
	"time"
)

const (
	defaultProbeTimeout   = 2 * time.Second
	defaultMaxConcurrency = 8
	defaultCacheWindow    = 500 * time.Millisecond
)

var errProbePanic = errors.New("probe panicked")

// HealthReport is the sanitized external readiness snapshot ("ok" or "degraded").
type HealthReport struct {
	Status string            `json:"status"`
	Ready  bool              `json:"ready"`
	Checks map[string]string `json:"checks,omitempty"`
}

func (r HealthReport) Clone() HealthReport {
	return HealthReport{Status: r.Status, Ready: r.Ready, Checks: maps.Clone(r.Checks)}
}

type namedProbe struct {
	name string
	hc   HealthChecker
}

type healthFlight struct {
	done   chan struct{}
	report HealthReport
}

// HealthOption configures a HealthRunner.
type HealthOption func(*HealthRunner) error

func WithProbeTimeout(d time.Duration) HealthOption {
	return func(r *HealthRunner) error {
		if d <= 0 {
			return errors.New("host: probe timeout must be positive")
		}
		r.probeTimeout = d
		return nil
	}
}

func WithMaxConcurrency(n int) HealthOption {
	return func(r *HealthRunner) error {
		if n <= 0 {
			return errors.New("host: max concurrency must be positive")
		}
		r.maxConcurrency = n
		return nil
	}
}

func WithCacheWindow(d time.Duration) HealthOption {
	return func(r *HealthRunner) error {
		if d < 0 {
			return errors.New("host: cache window must not be negative")
		}
		r.cacheWindow = d
		return nil
	}
}

func WithHealthLogger(l *slog.Logger) HealthOption {
	return func(r *HealthRunner) error {
		if l == nil {
			return errors.New("host: health logger must not be nil")
		}
		r.logger = l
		return nil
	}
}

func WithHealthComponents(cs ...Component) HealthOption {
	return func(r *HealthRunner) error {
		for _, c := range cs {
			if isNilValue(c) {
				return errors.New("host: health component must not be nil")
			}
			if hc, ok := c.(HealthChecker); ok {
				r.probes = append(r.probes, namedProbe{name: c.Name(), hc: hc})
			}
		}
		return nil
	}
}

func WithHealthCheck(name string, hc HealthChecker) HealthOption {
	return func(r *HealthRunner) error {
		if name == "" || isNilValue(hc) {
			return errors.New("host: health check requires non-empty name and non-nil checker")
		}
		r.probes = append(r.probes, namedProbe{name: name, hc: hc})
		return nil
	}
}

// HealthRunner runs bounded concurrent probes with singleflight, cache windowing,
// inner panic recovery, leak-warning timeouts, and sanitized output.
type HealthRunner struct {
	probes         []namedProbe
	probeTimeout   time.Duration
	maxConcurrency int
	cacheWindow    time.Duration
	logger         *slog.Logger

	mu        sync.Mutex
	inflight  *healthFlight
	cached    HealthReport
	cachedAt  time.Time
	hasCached bool
}

func NewHealthRunner(opts ...HealthOption) (*HealthRunner, error) {
	r := &HealthRunner{
		probeTimeout:   defaultProbeTimeout,
		maxConcurrency: defaultMaxConcurrency,
		cacheWindow:    defaultCacheWindow,
		logger:         slog.Default(),
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("host: nil health option")
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Check runs or coalesces readiness probes and returns a sanitized HealthReport.
func (r *HealthRunner) Check(ctx context.Context) HealthReport {
	if len(r.probes) == 0 {
		return HealthReport{Status: "ok", Ready: true}
	}

	r.mu.Lock()
	if r.cacheWindow > 0 && r.hasCached && time.Since(r.cachedAt) < r.cacheWindow {
		rep := r.cached.Clone()
		r.mu.Unlock()
		return rep
	}
	if r.inflight != nil {
		flight := r.inflight
		r.mu.Unlock()
		select {
		case <-flight.done:
			return flight.report.Clone()
		case <-ctx.Done():
			return HealthReport{Status: "degraded", Ready: false}
		}
	}
	flight := &healthFlight{done: make(chan struct{})}
	r.inflight = flight
	r.mu.Unlock()

	report := r.executeProbes(context.WithoutCancel(ctx))

	r.mu.Lock()
	r.cached = report.Clone()
	r.cachedAt = time.Now()
	r.hasCached = true
	flight.report = report
	r.inflight = nil
	close(flight.done)
	r.mu.Unlock()

	if ctx.Err() != nil {
		return HealthReport{Status: "degraded", Ready: false}
	}
	return report.Clone()
}

func (r *HealthRunner) executeProbes(ctx context.Context) HealthReport {
	sem := make(chan struct{}, r.maxConcurrency)
	results := make([]bool, len(r.probes))
	var wg sync.WaitGroup
	for i, p := range r.probes {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, pr namedProbe) {
			defer wg.Done()
			defer func() { <-sem }()
			results[idx] = r.runSingleProbe(ctx, pr)
		}(i, p)
	}
	wg.Wait()

	report := HealthReport{Status: "ok", Ready: true, Checks: make(map[string]string, len(r.probes))}
	for i, p := range r.probes {
		if results[i] {
			report.Checks[p.name] = "ok"
		} else {
			report.Status, report.Ready = "degraded", false
			report.Checks[p.name] = "degraded"
		}
	}
	return report
}

func (r *HealthRunner) runSingleProbe(parent context.Context, p namedProbe) bool {
	pCtx, cancel := context.WithTimeout(parent, r.probeTimeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				r.logger.ErrorContext(parent, "health probe panic",
					"component", p.name, "panic", rec, "stack", string(debug.Stack()))
				done <- errProbePanic
			}
		}()
		done <- p.hc.Health(pCtx)
	}()

	select {
	case err := <-done:
		if err != nil {
			if !errors.Is(err, errProbePanic) {
				r.logger.ErrorContext(parent, "health probe failed", "component", p.name, "error", err)
			}
			return false
		}
		return true
	case <-pCtx.Done():
		r.logger.WarnContext(parent, "health probe timed out; goroutine may leak if it ignores cancellation",
			"component", p.name, "timeout", r.probeTimeout, "cause", pCtx.Err())
		return false
	}
}
