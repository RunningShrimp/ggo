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
	"time"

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
}

func WithAdminName(v string) AdminOption { return func(c *adminCfg) error { c.name = v; return nil } }
func WithAdminAddr(v string) AdminOption { return func(c *adminCfg) error { c.addr = v; return nil } }
func WithReadinessGate(fn func() bool) AdminOption {
	return func(c *adminCfg) error {
		if fn == nil {
			return errors.New("obs: nil readiness gate")
		}
		c.readinessGate = fn
		return nil
	}
}
func WithHealthRunner(h *host.HealthRunner) AdminOption {
	return func(c *adminCfg) error { c.health = h; return nil }
}
func WithMetricsHandler(h http.Handler) AdminOption {
	return func(c *adminCfg) error { c.metrics = h; return nil }
}
func WithAdminLogger(l *slog.Logger) AdminOption {
	return func(c *adminCfg) error {
		if l == nil {
			return errors.New("obs: nil admin logger")
		}
		c.logger = l
		return nil
	}
}
func WithPprof(on bool) AdminOption { return func(c *adminCfg) error { c.pprof = &on; return nil } }
func WithAllowPublicAdminBind(on bool) AdminOption {
	return func(c *adminCfg) error { c.allowPublicBind = on; return nil }
}

type AdminServer struct {
	name, addr string
	srv        *http.Server
	ln         net.Listener
}

var _ host.Transport = (*AdminServer)(nil)

func NewAdminServer(opts ...AdminOption) (*AdminServer, error) {
	c := adminCfg{name: "obs.admin", addr: "127.0.0.1:9091", logger: slog.Default()}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("obs: nil admin option")
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	hp, _, err := net.SplitHostPort(c.addr)
	if err != nil {
		return nil, fmt.Errorf("obs: invalid addr %q: %w", c.addr, err)
	}
	ip := net.ParseIP(hp)
	if !c.allowPublicBind && hp != "localhost" && (ip == nil || (!ip.IsLoopback() && !ip.IsPrivate())) {
		return nil, fmt.Errorf("obs: admin addr %q must be loopback/private", c.addr)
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
	ln, err := net.Listen("tcp", a.addr)
	if err != nil {
		return host.EndpointAddr{}, fmt.Errorf("obs: bind %s: %w", a.addr, err)
	}
	a.ln = ln
	return host.EndpointAddr{Protocol: "http", Addr: ln.Addr().String()}, nil
}
func (a *AdminServer) Serve(context.Context) error {
	var err error
	if a.ln != nil {
		err = a.srv.Serve(a.ln)
	} else {
		err = a.srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func (a *AdminServer) Drain(ctx context.Context) error { return a.srv.Shutdown(ctx) }
