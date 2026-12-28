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

type AdminOption func(*adminCfg) error
type adminCfg struct {
	name, addr      string
	health          *host.HealthRunner
	readinessGate   func() bool
	metrics         http.Handler
	logger          *slog.Logger
	pprof           *bool
	allowPublicBind bool
	traces          *TraceBuffer
}

func WithAdminName(v string) AdminOption {
	return contract.CheckedOption(v != "", "obs: empty admin name", func(c *adminCfg) { c.name = v })
}
func WithAdminAddr(v string) AdminOption { return func(c *adminCfg) error { c.addr = v; return nil } }
func WithReadinessGate(fn func() bool) AdminOption {
	return contract.CheckedOption(fn != nil, "obs: nil readiness gate", func(c *adminCfg) { c.readinessGate = fn })
}
func WithTraceBuffer(buf *TraceBuffer) AdminOption {
	return contract.CheckedOption(buf != nil, "obs: nil trace buffer", func(c *adminCfg) { c.traces = buf })
}
func WithHealthRunner(h *host.HealthRunner) AdminOption {
	return func(c *adminCfg) error { c.health = h; return nil }
}
func WithMetricsHandler(h http.Handler) AdminOption {
	return func(c *adminCfg) error { c.metrics = h; return nil }
}
func WithAdminLogger(l *slog.Logger) AdminOption {
	return contract.CheckedOption(l != nil, "obs: nil admin logger", func(c *adminCfg) { c.logger = l })
}
func WithPprof(on bool) AdminOption { return func(c *adminCfg) error { c.pprof = &on; return nil } }
func WithAllowPublicAdminBind(on bool) AdminOption {
	return func(c *adminCfg) error { c.allowPublicBind = on; return nil }
}

type AdminServer struct {
	name, addr string
	srv        *http.Server
	mu         sync.Mutex
	ln         net.Listener
}

var _ host.Transport = (*AdminServer)(nil)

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
	mux := http.NewServeMux()
	if c.traces != nil {
		switch {
		case os.Getenv("GGO_DEV_TRACE_INSPECT") != "1":
			c.logger.Warn("trace buffer disabled, set GGO_DEV_TRACE_INSPECT=1 for local development")
		case c.allowPublicBind || !isLoopback:
			return nil, errors.New("obs: trace inspection requires loopback-only admin")
		default:
			mux.Handle("/debug/traces", c.traces.Handler())
		}
	}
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
	pprofOn := strings.EqualFold(os.Getenv("GGO_PPROF_ENABLED"), "true")
	if c.pprof != nil {
		pprofOn = *c.pprof
	}
	if pprofOn {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				c.logger.ErrorContext(context.WithoutCancel(r.Context()), "admin panic", "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		mux.ServeHTTP(w, r)
	})
	return &AdminServer{name: c.name, addr: c.addr, srv: &http.Server{
		Addr: c.addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20,
	}}, nil
}

func (a *AdminServer) Name() string             { return a.name }
func (a *AdminServer) Role() host.TransportRole { return host.RoleAdmin }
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
func (a *AdminServer) Serve(context.Context) error {
	a.mu.Lock()
	ln := a.ln
	a.mu.Unlock()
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
func (a *AdminServer) Drain(ctx context.Context) error { return a.srv.Shutdown(ctx) }
