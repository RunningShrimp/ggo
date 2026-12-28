package obs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
)

// AdminOption configures an AdminServer.
type AdminOption func(*adminCfg) error

type adminCfg struct {
	name, addr      string
	health          *host.HealthRunner
	readinessGate   func() bool
	metrics         http.Handler
	logger          *slog.Logger
	pprof           *bool
	allowPublicBind bool
}

// WithAdminName sets the transport name reported by AdminServer.
func WithAdminName(v string) AdminOption {
	return contract.CheckedOption(v != "", "obs: empty admin name", func(c *adminCfg) { c.name = v })
}

// WithAdminAddr sets the listen address for AdminServer.
func WithAdminAddr(v string) AdminOption {
	return func(c *adminCfg) error {
		c.addr = v
		return nil
	}
}

// WithReadinessGate overrides /readyz with a gate callback that marks the
// server draining (HTTP 503) whenever it returns false.
func WithReadinessGate(fn func() bool) AdminOption {
	return contract.CheckedOption(fn != nil, "obs: nil readiness gate", func(c *adminCfg) { c.readinessGate = fn })
}

// WithHealthRunner wires a host.HealthRunner into /readyz.
func WithHealthRunner(h *host.HealthRunner) AdminOption {
	return func(c *adminCfg) error {
		c.health = h
		return nil
	}
}

// WithMetricsHandler mounts h at /metrics. Nil and typed-nil handlers are rejected.
func WithMetricsHandler(h http.Handler) AdminOption {
	return contract.CheckedOption(!contract.IsNil(h), "obs: nil metrics handler", func(c *adminCfg) { c.metrics = h })
}

// WithAdminLogger sets the logger used for panic recovery inside AdminServer.
func WithAdminLogger(l *slog.Logger) AdminOption {
	return contract.CheckedOption(l != nil, "obs: nil admin logger", func(c *adminCfg) { c.logger = l })
}

// WithPprof explicitly enables or disables /debug/pprof/* endpoints.
// When enabled, binding is restricted to loopback addresses unless
// WithAllowPublicAdminBind(true) is also set, and WriteTimeout is disabled.
func WithPprof(on bool) AdminOption {
	return func(c *adminCfg) error {
		c.pprof = &on
		return nil
	}
}

// WithAllowPublicAdminBind allows AdminServer (and pprof when enabled) to bind
// beyond loopback/private interfaces.
func WithAllowPublicAdminBind(on bool) AdminOption {
	return func(c *adminCfg) error {
		c.allowPublicBind = on
		return nil
	}
}

// AdminServer serves operational endpoints (/healthz, /readyz, optional
// /metrics and /debug/pprof/*) as a host.Transport with RoleAdmin.
type AdminServer struct {
	name, addr string
	srv        *http.Server
	mu         sync.Mutex
	ln         net.Listener
}

var _ host.Transport = (*AdminServer)(nil)

// NewAdminServer builds a RoleAdmin HTTP server with safe bind defaults and
// HTTP timeouts.
func NewAdminServer(opts ...AdminOption) (*AdminServer, error) {
	c := adminCfg{name: "obs.admin", addr: "127.0.0.1:9091", logger: slog.Default()}
	if err := contract.ApplyOptions(&c, opts, "obs: nil admin option"); err != nil {
		return nil, err
	}
	hp, _, err := net.SplitHostPort(c.addr)
	if err != nil {
		return nil, fmt.Errorf("obs: invalid addr %q: %w", c.addr, err)
	}
	ip := net.ParseIP(hp)
	isLoopback := strings.EqualFold(hp, "localhost") || (ip != nil && ip.IsLoopback())
	if !c.allowPublicBind && !isLoopback && (ip == nil || !ip.IsPrivate()) {
		return nil, fmt.Errorf("obs: admin addr %q must be loopback/private", c.addr)
	}
	pprofOn := strings.EqualFold(os.Getenv("GGO_PPROF_ENABLED"), "true")
	if c.pprof != nil {
		pprofOn = *c.pprof
	}
	if pprofOn && !isLoopback && !c.allowPublicBind {
		return nil, fmt.Errorf("obs: pprof addr %q must be loopback unless public bind is enabled", c.addr)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		rep := host.HealthReport{Status: "ok", Ready: true}
		if c.readinessGate != nil && !c.readinessGate() {
			rep = host.HealthReport{Status: "draining"}
		} else if c.health != nil {
			rep = c.health.Check(r.Context())
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if !rep.Ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(rep)
	})
	if c.metrics != nil {
		mux.Handle("/metrics", c.metrics)
	}
	writeTimeout := 45 * time.Second
	if pprofOn {
		// Disable WriteTimeout so 60s+ CPU profiles and traces complete cleanly.
		writeTimeout = 0
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				c.logger.ErrorContext(
					context.WithoutCancel(r.Context()),
					"admin panic",
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		mux.ServeHTTP(w, r)
	})
	return &AdminServer{
		name: c.name,
		addr: c.addr,
		srv: &http.Server{
			Addr:              c.addr,
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      writeTimeout,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    1 << 20,
		},
	}, nil
}

// Name returns the configured transport name.
func (a *AdminServer) Name() string { return a.name }

// Role returns host.RoleAdmin.
func (a *AdminServer) Role() host.TransportRole { return host.RoleAdmin }

// Bind opens the TCP listener for AdminServer before Serve is called.
func (a *AdminServer) Bind(context.Context) (host.EndpointAddr, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ln != nil {
		return host.EndpointAddr{}, errors.New("obs: admin already bound")
	}
	ln, err := net.Listen("tcp", a.addr)
	if err != nil {
		return host.EndpointAddr{}, fmt.Errorf("obs: bind %s: %w", a.addr, err)
	}
	a.ln = ln
	return host.EndpointAddr{Protocol: "http", Addr: ln.Addr().String()}, nil
}

// Serve runs the admin HTTP server until Shutdown/Drain is called or ctx is canceled.
func (a *AdminServer) Serve(ctx context.Context) error {
	if ctx == nil {
		return errors.New("obs: nil context")
	}
	a.mu.Lock()
	ln := a.ln
	a.mu.Unlock()
	if ctx.Err() != nil {
		if ln != nil {
			_ = ln.Close()
		}
		return nil
	}
	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = a.srv.Shutdown(shutdownCtx)
	})
	defer stop()
	var err error
	if ln != nil {
		err = a.srv.Serve(ln)
	} else {
		err = a.srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Drain gracefully shuts down the admin HTTP server within ctx.
func (a *AdminServer) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("obs: nil context")
	}
	return a.srv.Shutdown(ctx)
}
