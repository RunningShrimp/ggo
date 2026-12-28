package obs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
)

type countedProbe struct{ calls atomic.Int32 }

func (*countedProbe) Name() string                   { return "probe" }
func (p *countedProbe) Health(context.Context) error { p.calls.Add(1); return nil }

func TestAdminReadyzFollowsHostReadyGate(t *testing.T) {
	if _, err := NewAdminServer(WithReadinessGate(nil)); err == nil {
		t.Fatal("nil gate")
	}
	p := new(countedProbe)
	hr, err := host.NewHealthRunner(host.WithHealthComponents(p))
	if err != nil {
		t.Fatal(err)
	}
	var ready bool
	a, err := NewAdminServer(WithHealthRunner(hr), WithReadinessGate(func() bool { return ready }))
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []bool{false, true, false} {
		ready = state
		w := httptest.NewRecorder()
		a.srv.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
		if !state && (w.Code != 503 || !strings.Contains(w.Body.String(), `"status":"draining"`) || !strings.Contains(w.Body.String(), `"ready":false`)) {
			t.Fatalf("gate %d %s", w.Code, w.Body.String())
		}
		if state && w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("probes %d", n)
	}
}

func TestAdminPprofGateWriteTimeoutMetricsNilAndServeCtx(t *testing.T) {
	// WithMetricsHandler rejects untyped nil and typed-nil handlers.
	if _, err := NewAdminServer(WithMetricsHandler(nil)); err == nil {
		t.Fatal("expected nil metrics handler rejected")
	}
	if _, err := NewAdminServer(WithMetricsHandler((*http.ServeMux)(nil))); err == nil {
		t.Fatal("expected typed-nil metrics handler rejected")
	}

	// pprof is restricted to loopback unless WithAllowPublicAdminBind(true) is set.
	for _, addr := range []string{"10.0.0.1:9091", "0.0.0.0:0"} {
		if _, err := NewAdminServer(WithAdminAddr(addr), WithPprof(true)); err == nil {
			t.Fatalf("expected pprof on %s to be rejected without public bind opt-in", addr)
		}
	}
	pub, err := NewAdminServer(WithAdminAddr("0.0.0.0:0"), WithPprof(true), WithAllowPublicAdminBind(true))
	if err != nil {
		t.Fatalf("expected pprof with AllowPublicAdminBind to succeed: %v", err)
	}
	if pub.srv.WriteTimeout != 0 {
		t.Fatalf("pprof WriteTimeout = %v, want 0", pub.srv.WriteTimeout)
	}
	// Disabled pprof keeps 45s WriteTimeout.
	noPprof, err := NewAdminServer(WithAdminAddr("127.0.0.1:0"), WithPprof(false))
	if err != nil {
		t.Fatal(err)
	}
	if noPprof.srv.WriteTimeout != 45*time.Second {
		t.Fatalf("non-pprof WriteTimeout = %v, want 45s", noPprof.srv.WriteTimeout)
	}
	// /debug/traces is removed even when GGO_DEV_TRACE_INSPECT=1.
	t.Setenv("GGO_DEV_TRACE_INSPECT", "1")
	noTraces, err := NewAdminServer(WithAdminAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	tw := httptest.NewRecorder()
	noTraces.srv.Handler.ServeHTTP(tw, httptest.NewRequest("GET", "/debug/traces", nil))
	if tw.Code != http.StatusNotFound {
		t.Fatalf("/debug/traces status = %d, want 404", tw.Code)
	}

	// Serve(nil) and Drain(nil) return errors.
	//lint:ignore SA1012 intentionally verifying nil context guard
	if err := noTraces.Serve(nil); err == nil {
		t.Fatal("expected Serve(nil) error")
	}
	//lint:ignore SA1012 intentionally verifying nil context guard
	if err := noTraces.Drain(nil); err == nil {
		t.Fatal("expected Drain(nil) error")
	}

	// Serve(ctx) shuts down cleanly when ctx is canceled.
	srv, err := NewAdminServer(WithAdminAddr("127.0.0.1:0"), WithPprof(true))
	if err != nil {
		t.Fatal(err)
	}
	if srv.srv.WriteTimeout != 0 {
		t.Fatalf("loopback pprof WriteTimeout = %v, want 0", srv.srv.WriteTimeout)
	}
	if _, err := srv.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve after cancel returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit after ctx cancellation")
	}

	// Pre-canceled Serve(ctx) closes bound listener and returns nil immediately.
	preSrv, err := NewAdminServer(WithAdminAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preSrv.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	canceled, cfn := context.WithCancel(t.Context())
	cfn()
	if err := preSrv.Serve(canceled); err != nil {
		t.Fatalf("pre-canceled Serve returned %v", err)
	}
}
