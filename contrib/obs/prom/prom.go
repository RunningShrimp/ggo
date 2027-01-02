// Package promobs exposes an isolated Prometheus registry, OpenMetrics handler with exemplars,
// and low-cardinality HTTP middleware for core/httpx.
package promobs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/contrib/obs/internal/obshttp"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	unmatchedRoute   = "UNMATCHED"
	overflowRoute    = "OVERFLOW"
	maxTraceIDLen    = 64
	defaultMaxRoutes = 256
)

// Option configures a Prometheus Metrics instance.
type Option func(*config) error

type config struct {
	buckets        []float64
	goCollectors   bool
	maxRoutes      int
	traceExtractor spi.TraceExtractor
}

// WithBuckets configures strictly increasing positive histogram latency buckets in seconds.
func WithBuckets(buckets []float64) Option {
	return func(c *config) error {
		if len(buckets) == 0 {
			return errors.New("promobs: buckets must not be empty")
		}
		for i, b := range buckets {
			if math.IsNaN(b) || math.IsInf(b, 0) || b <= 0 {
				return fmt.Errorf("promobs: bucket[%d] must be finite and > 0, got %v", i, b)
			}
			if i > 0 && b <= buckets[i-1] {
				return fmt.Errorf("promobs: buckets must be strictly increasing at index %d", i)
			}
		}
		c.buckets = slices.Clone(buckets)
		return nil
	}
}

// WithGoCollectors controls registration of standard Go and process collectors.
func WithGoCollectors(enabled bool) Option {
	return func(c *config) error {
		c.goCollectors = enabled
		return nil
	}
}

// WithMaxRoutes bounds distinct route label values recorded before collapsing overflow to "OVERFLOW".
func WithMaxRoutes(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return errors.New("promobs: max routes must be positive")
		}
		c.maxRoutes = n
		return nil
	}
}

// WithTraceExtractor sets the trace ID extractor attached to OpenMetrics exemplars.
func WithTraceExtractor(fn spi.TraceExtractor) Option {
	return func(c *config) error {
		c.traceExtractor = fn
		return nil
	}
}

// Metrics holds HTTP metrics registered on an isolated Prometheus registry.
type Metrics struct {
	registry       *prometheus.Registry
	requests       *prometheus.CounterVec
	duration       *prometheus.HistogramVec
	inFlight       prometheus.Gauge
	traceExtractor spi.TraceExtractor
	maxRoutes      int
	routeMu        sync.RWMutex
	knownRoutes    map[string]struct{}
}

// NewMetrics constructs an isolated Prometheus registry with HTTP and optional Go/process collectors.
func NewMetrics(opts ...Option) (*Metrics, error) {
	cfg := &config{
		buckets:      []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		goCollectors: true,
		maxRoutes:    defaultMaxRoutes,
	}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("promobs: option[%d] is nil", i)
		}
		if err := opt(cfg); err != nil {
			return nil, err
		}
	}
	reg := prometheus.NewRegistry()
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests handled.",
	}, []string{"method", "route", "status"})
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request latency distribution in seconds.",
		Buckets: cfg.buckets,
	}, []string{"method", "route"})
	inFlight := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "http_requests_in_flight",
		Help: "Current number of in-flight HTTP requests.",
	})
	if err := reg.Register(requests); err != nil {
		return nil, fmt.Errorf("promobs: register requests counter: %w", err)
	}
	if err := reg.Register(duration); err != nil {
		return nil, fmt.Errorf("promobs: register duration histogram: %w", err)
	}
	if err := reg.Register(inFlight); err != nil {
		return nil, fmt.Errorf("promobs: register in_flight gauge: %w", err)
	}
	if cfg.goCollectors {
		if err := reg.Register(collectors.NewGoCollector()); err != nil {
			return nil, fmt.Errorf("promobs: register go collector: %w", err)
		}
		if err := reg.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})); err != nil {
			return nil, fmt.Errorf("promobs: register process collector: %w", err)
		}
	}
	return &Metrics{
		registry:       reg,
		requests:       requests,
		duration:       duration,
		inFlight:       inFlight,
		traceExtractor: cfg.traceExtractor,
		maxRoutes:      cfg.maxRoutes,
		knownRoutes:    make(map[string]struct{}),
	}, nil
}

// Registry returns the isolated Prometheus registry backing this Metrics instance.
func (m *Metrics) Registry() *prometheus.Registry { return m.registry }

// Handler returns an HTTP scrape handler with OpenMetrics enabled for Trace Exemplars.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{
		EnableOpenMetrics: true,
	})
}

func (m *Metrics) boundRoute(route string) string {
	if route == "" || !utf8.ValidString(route) {
		return unmatchedRoute
	}
	m.routeMu.RLock()
	_, ok := m.knownRoutes[route]
	m.routeMu.RUnlock()
	if ok {
		return route
	}
	m.routeMu.Lock()
	defer m.routeMu.Unlock()
	if _, ok := m.knownRoutes[route]; ok {
		return route
	}
	if len(m.knownRoutes) >= m.maxRoutes {
		return overflowRoute
	}
	m.knownRoutes[route] = struct{}{}
	return route
}

func normalizeStatus(code int) string {
	if code < 100 || code > 599 {
		return "0"
	}
	return strconv.Itoa(code)
}

// ObserveRequest records a single HTTP request metric, rejecting NaN, Inf, or negative durations.
func (m *Metrics) ObserveRequest(ctx context.Context, method, route string, status int, seconds float64) error {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return fmt.Errorf("promobs: invalid histogram observation %v", seconds)
	}
	nm := obshttp.NormalizeMethod(method)
	nr := m.boundRoute(route)
	ns := normalizeStatus(status)
	m.requests.WithLabelValues(nm, nr, ns).Inc() // ggo:allow GGO007 [routes bounded by maxRoutes with OVERFLOW]
	obs := m.duration.WithLabelValues(nm, nr)    // ggo:allow GGO007 [routes bounded by maxRoutes with OVERFLOW]
	if m.traceExtractor != nil && ctx != nil {
		if tid, _ := m.traceExtractor(ctx); tid != "" && len(tid) <= maxTraceIDLen && utf8.ValidString(tid) {
			if eo, ok := obs.(prometheus.ExemplarObserver); ok {
				eo.ObserveWithExemplar(seconds, prometheus.Labels{"trace_id": tid})
				return nil
			}
		}
	}
	obs.Observe(seconds)
	return nil
}

// Middleware is recommended with pre-auth httpx.WithMiddleware so 401/403/404/405/413/429
// responses are captured alongside the matched route pattern stored in shared request state.
func (m *Metrics) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			m.inFlight.Inc()

			rec := obshttp.NewStatusRecorder(w)
			panicked := true
			defer func() {
				m.inFlight.Dec()
				status := rec.Status()
				if panicked {
					if status == 0 {
						status = http.StatusInternalServerError
					}
				} else if status == 0 {
					status = http.StatusOK
				}
				// Guard against clock skew yielding negative duration.
				dur := time.Since(start).Seconds()
				if dur < 0 || math.IsNaN(dur) || math.IsInf(dur, 0) {
					return
				}
				_ = m.ObserveRequest(r.Context(), r.Method, httpx.RoutePattern(r.Context()), status, dur)
			}()
			next.ServeHTTP(rec, r)
			panicked = false
		})
	}
}
