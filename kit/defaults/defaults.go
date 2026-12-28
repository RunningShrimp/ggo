// Package defaults assembles a host suite from core contracts. Pass registration
// to WithHTTP or supply an empty HTTP server before declaring any routes.
package defaults

import (
	"cmp"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

type suiteCfg struct {
	name           string
	logger         *slog.Logger
	host           host.Suite
	http, httpOpts []httpx.Option
	ts             []host.Transport
	server         *httpx.Server
	register       func(*httpx.Server)
	ready          bool
}
type Option func(*suiteCfg) error

func onHost(o host.Option) Option {
	return func(c *suiteCfg) error { c.host = append(c.host, o); return nil }
}
func onHTTP(o httpx.Option) Option {
	return func(c *suiteCfg) error { c.http = append(c.http, o); return nil }
}
func WithServiceName(name string) Option {
	return func(c *suiteCfg) error { c.name = name; return nil }
}
func WithLogger(l *slog.Logger) Option           { return func(c *suiteCfg) error { c.logger = l; return nil } }
func WithReadinessGate() Option                  { return func(c *suiteCfg) error { c.ready = true; return nil } }
func WithShutdownTimeout(d time.Duration) Option { return onHost(host.WithShutdownTimeout(d)) }
func WithDrainDelay(d time.Duration) Option      { return onHost(host.WithDrainDelay(d)) }
func WithComponents(cs ...host.Component) Option { return onHost(host.WithComponents(cs...)) }
func WithTransports(ts ...host.Transport) Option {
	return func(c *suiteCfg) error { c.ts = append(c.ts, ts...); return nil }
}
func errOption(msg string) Option { return func(*suiteCfg) error { return errors.New(msg) } }
func WithAdminTransport(t host.Transport) Option {
	if contract.IsNil(t) || t.Role() != host.RoleAdmin {
		return errOption("defaults: invalid admin transport")
	}
	return WithTransports(t)
}
func WithAuthenticator(a contract.Authenticator) Option {
	return onHTTP(httpx.WithAuthVerifier(contract.AuthenticatorToHTTP(a, "")))
}
func WithTraceExtractor(fn spi.TraceExtractor) Option {
	if fn == nil {
		return errOption("defaults: nil trace extractor")
	}
	return onHTTP(httpx.WithTraceExtractor(fn))
}
func WithMiddleware(mws ...spi.Middleware) Option { return onHTTP(httpx.WithInvokerMiddleware(mws...)) }
func WithLimiter(l spi.Limiter) Option {
	if contract.IsNil(l) {
		return errOption("defaults: nil limiter")
	}
	return onHTTP(httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				next.ServeHTTP(w, r)
				return
			}
			ctx := r.Context()
			p, _ := contract.PrincipalFromContext(ctx)
			ok, wait, err := l.Allow(ctx, cmp.Or(p.Subject, "anonymous"))
			if err == nil && ok {
				next.ServeHTTP(w, r)
				return
			}
			ce := contract.NewError(contract.KindRateLimited, "", "rate limit exceeded")
			if err != nil {
				ce = contract.NewError(contract.KindUnavailable, "", "service unavailable")
			} else {
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
			}
			_ = spi.NewJSONErrorCodec().EncodeError(w, r, ce, ce.HTTPStatus(), contract.RequestIDFromContext(ctx), contract.TraceIDFromContext(ctx))
		})
	}))
}
func WithHTTP(register func(*httpx.Server), opts ...httpx.Option) Option {
	return func(c *suiteCfg) error {
		if register == nil || c.register != nil {
			return errors.New("defaults: missing or duplicate HTTP registration")
		}
		s, err := httpx.New()
		if err != nil {
			return err
		}
		c.server, c.register, c.httpOpts = s, register, slices.Clone(opts)
		c.ts = append(c.ts, s)
		return nil
	}
}

// EnterpriseSuite configures HTTP governance before invokers capture middleware.
func EnterpriseSuite(opts ...Option) (host.Suite, error) {
	c := &suiteCfg{name: "ggo", logger: slog.Default(), host: host.Suite{host.WithDrainDelay(3 * time.Second), host.WithShutdownTimeout(30 * time.Second)}}
	if err := contract.ApplyOptions(c, opts, "defaults: nil option"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.name) == "" || c.logger == nil {
		return nil, errors.New("defaults: invalid service name or logger")
	}
	log := c.logger.With("service.name", c.name)
	c.host = append(c.host, host.WithLogger(log), host.WithTransports(c.ts...))
	if _, err := host.New(c.host...); err != nil {
		return nil, err
	}
	var ref atomic.Pointer[host.Host]
	if c.ready {
		c.host = append(c.host, func(h *host.Host) error { ref.Store(h); return nil })
	}
	needsHTTP := c.ready || len(c.http) > 0
	for _, t := range c.ts {
		s, ok := t.(*httpx.Server)
		if !ok {
			continue
		}
		needsHTTP = false
		if len(s.Endpoints()) != 0 {
			return nil, errors.New("defaults: configure HTTP before declaring routes")
		}
		all := []httpx.Option{httpx.WithLogger(log), httpx.WithReadHeaderTimeout(5 * time.Second), httpx.WithWriteTimeout(30 * time.Second)}
		if s == c.server {
			all = append(all, c.httpOpts...)
		}
		if err := contract.ApplyOptions(s, append(all, c.http...), "defaults: nil httpx option"); err != nil {
			return nil, err
		}
		if c.ready {
			s.Raw("GET", "/readyz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if h := ref.Load(); h == nil || !h.Ready() || !h.HealthRunner().Check(r.Context()).Ready {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}), httpx.Public())
		}
		if s == c.server {
			c.register(s)
			if err := s.Build(); err != nil {
				return nil, err
			}
		}
	}
	if needsHTTP {
		return nil, errors.New("defaults: HTTP options require an HTTP transport")
	}
	return c.host, nil
}
