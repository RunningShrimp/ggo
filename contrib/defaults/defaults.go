// Package defaults wires the optional enterprise stack into a single-use
// host suite. OIDC keys and an HTTP route registrar must be supplied explicitly.
package defaults

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/RunningShrimp/ggo/contrib/auth/oidc"
	"github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	base "github.com/RunningShrimp/ggo/kit/defaults"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

type config struct {
	name, admin string
	register    func(*httpx.Server)
	http        []httpx.Option
	oidc        []oidc.Option
	tracing     []otelobs.Option
	limit       []resilience.LimiterOption
}
type Option func(*config) error

func WithServiceName(name string) Option { return func(c *config) error { c.name = name; return nil } }
func WithOIDC(opts ...oidc.Option) Option {
	return func(c *config) error { c.oidc = append(c.oidc, opts...); return nil }
}
func WithAdminAddr(addr string) Option { return func(c *config) error { c.admin = addr; return nil } }
func WithTracing(opts ...otelobs.Option) Option {
	return func(c *config) error { c.tracing = append(c.tracing, opts...); return nil }
}
func WithLimiter(opts ...resilience.LimiterOption) Option {
	return func(c *config) error { c.limit = append(c.limit, opts...); return nil }
}
func WithHTTP(register func(*httpx.Server), opts ...httpx.Option) Option {
	return func(c *config) error {
		if register == nil || c.register != nil {
			return errors.New("defaults: missing or duplicate HTTP registration")
		}
		c.register, c.http = register, append(c.http, opts...)
		return nil
	}
}

// NewEnterpriseHostSuite defaults to a private admin listener and a global
// 100 requests/second limit with burst 100. WithLimiter replaces that policy.
func NewEnterpriseHostSuite(opts ...Option) (suite host.Suite, err error) {
	c := config{name: "ggo", admin: "127.0.0.1:9091"}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("defaults: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	verifier, err := oidc.NewVerifier(c.oidc...)
	if err != nil {
		return nil, err
	}
	if len(c.limit) == 0 {
		c.limit = []resilience.LimiterOption{resilience.WithGlobal(100, 100)}
	}
	limiter, err := resilience.NewLocalLimiter(c.limit...)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	traceOpts := make([]otelobs.Option, 0, len(c.tracing)+1)
	traceOpts = append(traceOpts, otelobs.WithServiceName(c.name))
	traceOpts = append(traceOpts, c.tracing...)
	trace, err := otelobs.NewProvider(ctx, traceOpts...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, trace.OnStop(ctx))
		}
	}()
	extract := trace.TraceExtractor()
	log, err := obs.NewLogger(obs.WithServiceName(c.name), obs.WithTraceExtractor(extract))
	if err != nil {
		return nil, err
	}
	metrics, err := promobs.NewMetrics(promobs.WithTraceExtractor(extract))
	if err != nil {
		return nil, err
	}
	var ref atomic.Pointer[host.Host]
	ready := func() bool { h := ref.Load(); return h != nil && h.Ready() }
	admin, err := obs.NewAdminServer(obs.WithAdminAddr(c.admin), obs.WithAdminLogger(log), obs.WithReadinessGate(ready), obs.WithMetricsHandler(metrics.Handler()), obs.WithPprof(false))
	if err != nil {
		return nil, err
	}
	httpOpts := make([]httpx.Option, 0, len(c.http)+2)
	httpOpts = append(httpOpts, httpx.WithMiddleware(trace.Middleware()))
	httpOpts = append(httpOpts, c.http...)
	httpOpts = append(httpOpts, httpx.WithPostAuthMiddleware(metrics.Middleware()))
	suite, err = base.EnterpriseSuite(
		base.WithServiceName(c.name), base.WithLogger(log),
		base.WithComponents(trace, verifier), base.WithAuthenticator(verifier),
		base.WithLimiter(limiter), base.WithTraceExtractor(extract),
		base.WithAdminTransport(admin), base.WithHTTP(c.register, httpOpts...),
	)
	if err != nil {
		return nil, err
	}
	return append(suite, func(h *host.Host) error { ref.Store(h); return nil }), nil
}
