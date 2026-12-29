// Package otelobs wraps OpenTelemetry tracing for core/spi and core/host without mutating global state.
package otelobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultName            = "otel"
	defaultServiceName     = "ggo-service"
	defaultShutdownTimeout = 5 * time.Second
	instrumentationName    = "github.com/RunningShrimp/ggo/contrib/obs/otel"
	otherMethod            = "OTHER"
)

// Option configures an OpenTelemetry tracing Provider.
type Option func(*config) error

type config struct {
	name            string
	serviceName     string
	serviceVersion  string
	shutdownTimeout time.Duration
	sampler         sdktrace.Sampler
	res             *resource.Resource
	exporters       []sdktrace.SpanExporter
	processors      []sdktrace.SpanProcessor
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("otelobs: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithServiceName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("otelobs: service name must be non-empty")
		}
		c.serviceName = name
		return nil
	}
}

func WithServiceVersion(version string) Option {
	return func(c *config) error {
		if version == "" {
			return errors.New("otelobs: service version must be non-empty")
		}
		c.serviceVersion = version
		return nil
	}
}

func WithShutdownTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("otelobs: shutdown timeout must be positive")
		}
		c.shutdownTimeout = d
		return nil
	}
}

func WithSampler(s sdktrace.Sampler) Option {
	return func(c *config) error {
		if contract.IsNil(s) {
			return errors.New("otelobs: sampler must not be nil")
		}
		c.sampler = s
		return nil
	}
}

func WithResource(r *resource.Resource) Option {
	return func(c *config) error {
		if r == nil {
			return errors.New("otelobs: resource must not be nil")
		}
		c.res = r
		return nil
	}
}

func WithExporter(exp sdktrace.SpanExporter) Option {
	return func(c *config) error {
		if contract.IsNil(exp) {
			return errors.New("otelobs: exporter must not be nil")
		}
		c.exporters = append(c.exporters, exp)
		return nil
	}
}

func WithSpanProcessor(sp sdktrace.SpanProcessor) Option {
	return func(c *config) error {
		if contract.IsNil(sp) {
			return errors.New("otelobs: span processor must not be nil")
		}
		c.processors = append(c.processors, sp)
		return nil
	}
}

// Provider manages an isolated OpenTelemetry TracerProvider and composite W3C propagator.
type Provider struct {
	name            string
	shutdownTimeout time.Duration
	tp              *sdktrace.TracerProvider
	tracer          trace.Tracer
	propagator      propagation.TextMapPropagator
	stopOnce        sync.Once
	stopErr         error
}

// NewProvider builds an isolated OpenTelemetry tracing Provider implementing host.Component.
func NewProvider(ctx context.Context, opts ...Option) (*Provider, error) {
	if ctx == nil {
		return nil, errors.New("otelobs: context must not be nil")
	}
	cfg := &config{
		name:            defaultName,
		serviceName:     defaultServiceName,
		shutdownTimeout: defaultShutdownTimeout,
	}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("otelobs: option[%d] is nil", i)
		}
		if err := opt(cfg); err != nil {
			return nil, err
		}
	}
	res := cfg.res
	if res == nil {
		attrs := []attribute.KeyValue{attribute.String("service.name", cfg.serviceName)}
		if cfg.serviceVersion != "" {
			attrs = append(attrs, attribute.String("service.version", cfg.serviceVersion))
		}
		var err error
		res, err = resource.New(ctx, resource.WithAttributes(attrs...))
		if err != nil {
			return nil, fmt.Errorf("otelobs: build resource: %w", err)
		}
	}
	tpOpts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	if cfg.sampler != nil {
		tpOpts = append(tpOpts, sdktrace.WithSampler(cfg.sampler))
	}
	for _, exp := range cfg.exporters {
		tpOpts = append(tpOpts, sdktrace.WithBatcher(exp, sdktrace.WithExportTimeout(cfg.shutdownTimeout)))
	}
	for _, sp := range cfg.processors {
		tpOpts = append(tpOpts, sdktrace.WithSpanProcessor(sp))
	}
	tp := sdktrace.NewTracerProvider(tpOpts...)
	return &Provider{
		name:            cfg.name,
		shutdownTimeout: cfg.shutdownTimeout,
		tp:              tp,
		tracer:          tp.Tracer(instrumentationName),
		propagator:      propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
	}, nil
}

func (p *Provider) Name() string { return p.name }

func (p *Provider) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("otelobs: OnStart requires non-nil context")
	}
	return ctx.Err()
}

// OnStop shuts down the TracerProvider and flushes pending spans with a bounded timeout.
func (p *Provider) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("otelobs: OnStop requires non-nil context")
	}
	p.stopOnce.Do(func() {
		flushCtx, cancel := context.WithTimeout(ctx, p.shutdownTimeout)
		defer cancel()
		p.stopErr = p.tp.Shutdown(flushCtx)
	})
	return p.stopErr
}

func (p *Provider) TracerProvider() *sdktrace.TracerProvider  { return p.tp }
func (p *Provider) Propagator() propagation.TextMapPropagator { return p.propagator }

// TraceExtractor returns a core/spi.TraceExtractor bound to this provider's spans.
func (p *Provider) TraceExtractor() spi.TraceExtractor {
	return func(ctx context.Context) (string, string) {
		if ctx == nil {
			return "", ""
		}
		sc := trace.SpanContextFromContext(ctx)
		if !sc.IsValid() {
			return "", ""
		}
		return sc.TraceID().String(), sc.SpanID().String()
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
func (r *statusRecorder) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(code)
		return
	}
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func normalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodHead, http.MethodOptions:
		return method
	default:
		return otherMethod
	}
}

// Middleware propagates W3C tracecontext and baggage headers and records a server span.
func (p *Provider) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := normalizeMethod(r.Method)
			ctx := p.propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			ctx, span := p.tracer.Start(ctx, method,
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(attribute.String("http.request.method", method)),
			)

			rec := &statusRecorder{ResponseWriter: w}
			req := r.WithContext(ctx)
			panicked := true
			defer func() {
				status := rec.status
				if panicked {
					status = http.StatusInternalServerError
					span.SetStatus(codes.Error, "panic")
				} else if status == 0 {
					status = http.StatusOK
				}
				span.SetAttributes(attribute.Int("http.response.status_code", status))
				if route := httpx.RoutePattern(req.Context()); route != "" {
					span.SetName(method + " " + route)
					span.SetAttributes(attribute.String("http.route", route))
				}
				if !panicked && status >= http.StatusInternalServerError {
					span.SetStatus(codes.Error, http.StatusText(status))
				}
				span.End()
			}()
			next.ServeHTTP(rec, req)
			panicked = false
		})
	}
}

type roundTripper struct {
	base       http.RoundTripper
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
}

// WrapRoundTripper wraps base to inject W3C traceparent/tracestate headers and emit client spans.
func (p *Provider) WrapRoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &roundTripper{base: base, tracer: p.tracer, propagator: p.propagator}
}

func sanitizeRoundTripError(err error) error {
	recorded := err
	for {
		urlErr, ok := errors.AsType[*url.Error](recorded)
		if !ok || urlErr == nil {
			return recorded
		}
		if urlErr.Err == nil {
			return errors.New("http request failed")
		}
		recorded = urlErr.Err
	}
}

func (rt *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	method := normalizeMethod(req.Method)
	ctx, span := rt.tracer.Start(req.Context(), method,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("http.request.method", method)),
	)
	defer span.End()

	clone := req.Clone(ctx)
	rt.propagator.Inject(ctx, propagation.HeaderCarrier(clone.Header))

	resp, err := rt.base.RoundTrip(clone)
	if err != nil {
		recorded := sanitizeRoundTripError(err)
		span.RecordError(recorded)
		span.SetStatus(codes.Error, recorded.Error())
		return nil, err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	if resp.StatusCode >= http.StatusInternalServerError {
		span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
	}
	return resp, nil
}
