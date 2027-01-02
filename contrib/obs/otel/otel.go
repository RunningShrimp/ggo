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

	"github.com/RunningShrimp/ggo/contrib/obs/internal/obshttp"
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
)

// Option configures an OpenTelemetry tracing Provider.
type Option func(*config) error

type config struct {
	name             string
	serviceName      string
	serviceVersion   string
	shutdownTimeout  time.Duration
	propagateBaggage bool
	sampler          sdktrace.Sampler
	res              *resource.Resource
	exporters        []sdktrace.SpanExporter
	processors       []sdktrace.SpanProcessor
}

// WithName sets the component name reported to host.Host.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "otelobs: name must be non-empty", func(c *config) { c.name = name })
}

// WithServiceName sets the service.name resource attribute.
func WithServiceName(name string) Option {
	return contract.CheckedOption(name != "", "otelobs: service name must be non-empty", func(c *config) {
		c.serviceName = name
	})
}

// WithServiceVersion sets the service.version resource attribute.
func WithServiceVersion(version string) Option {
	return contract.CheckedOption(version != "", "otelobs: service version must be non-empty", func(c *config) {
		c.serviceVersion = version
	})
}

// WithShutdownTimeout sets the bounded flush timeout used during OnStop.
func WithShutdownTimeout(d time.Duration) Option {
	return contract.CheckedOption(d > 0, "otelobs: shutdown timeout must be positive", func(c *config) {
		c.shutdownTimeout = d
	})
}

// WithBaggagePropagation opts egress WrapRoundTripper calls into propagating W3C Baggage headers.
func WithBaggagePropagation(enabled bool) Option {
	return contract.CheckedOption(true, "", func(c *config) { c.propagateBaggage = enabled })
}

// WithSampler sets the OpenTelemetry trace sampler.
func WithSampler(s sdktrace.Sampler) Option {
	return contract.CheckedOption(!contract.IsNil(s), "otelobs: sampler must not be nil", func(c *config) {
		c.sampler = s
	})
}

// WithResource sets a custom OpenTelemetry resource.
func WithResource(r *resource.Resource) Option {
	return contract.CheckedOption(r != nil, "otelobs: resource must not be nil", func(c *config) { c.res = r })
}

// WithExporter appends a batch span exporter to the isolated TracerProvider.
func WithExporter(exp sdktrace.SpanExporter) Option {
	return contract.CheckedOption(!contract.IsNil(exp), "otelobs: exporter must not be nil", func(c *config) {
		c.exporters = append(c.exporters, exp)
	})
}

// WithSpanProcessor appends a span processor to the isolated TracerProvider.
func WithSpanProcessor(sp sdktrace.SpanProcessor) Option {
	return contract.CheckedOption(!contract.IsNil(sp), "otelobs: span processor must not be nil", func(c *config) {
		c.processors = append(c.processors, sp)
	})
}

// Provider manages an isolated OpenTelemetry TracerProvider and composite W3C propagator.
type Provider struct {
	name             string
	shutdownTimeout  time.Duration
	tp               *sdktrace.TracerProvider
	tracer           trace.Tracer
	propagator       propagation.TextMapPropagator
	egressPropagator propagation.TextMapPropagator
	stopOnce         sync.Once
	stopErr          error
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
	composite := propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
	var egress propagation.TextMapPropagator = propagation.TraceContext{}
	if cfg.propagateBaggage {
		egress = composite
	}
	return &Provider{
		name:             cfg.name,
		shutdownTimeout:  cfg.shutdownTimeout,
		tp:               tp,
		tracer:           tp.Tracer(instrumentationName),
		propagator:       composite,
		egressPropagator: egress,
	}, nil
}

// Name returns the configured component name.
func (p *Provider) Name() string { return p.name }

// OnStart validates ctx before starting traffic.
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

// TracerProvider returns the isolated SDK TracerProvider.
func (p *Provider) TracerProvider() *sdktrace.TracerProvider { return p.tp }

// Propagator returns the composite W3C propagator used for ingress extraction.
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

// Middleware propagates W3C tracecontext and baggage headers and records a server span.
func (p *Provider) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method := obshttp.NormalizeMethod(r.Method)
			ctx := p.propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			ctx, span := p.tracer.Start(ctx, method,
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(attribute.String("http.request.method", method)),
			)

			rec := obshttp.NewStatusRecorder(w)
			req := r.WithContext(ctx)
			panicked := true
			defer func() {
				status := rec.Status()
				if panicked {
					if status == 0 {
						status = http.StatusInternalServerError
					}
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

// WrapRoundTripper wraps base to inject egress W3C headers and emit client spans.
// Baggage is omitted by default unless WithBaggagePropagation(true) is configured.
func (p *Provider) WrapRoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &roundTripper{base: base, tracer: p.tracer, propagator: p.egressPropagator}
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

// RoundTrip records a client span and injects configured W3C headers into a cloned request.
func (rt *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	method := obshttp.NormalizeMethod(req.Method)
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
