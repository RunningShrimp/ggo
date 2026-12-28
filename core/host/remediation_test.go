package host_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestHostRunNilAndPhase4CancelAndClosedSignal(t *testing.T) {
	h, err := host.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Run(nil); err == nil {
		t.Fatal("expected error for Run(nil)")
	}

	// Cancel ctx during Phase 4 health check: must NOT Register or Deregister.
	ctx, cancel := context.WithCancel(t.Context())
	var regCalls, deregCalls atomic.Int32
	hc := &fakeComponent{name: "db", healthFn: func(context.Context) error {
		cancel()
		return nil
	}}
	reg := &deregTrackingRegistry{regCalls: &regCalls, deregCalls: &deregCalls}
	h2, err := host.New(host.WithComponents(hc), host.WithRegistry(reg, spi.ServiceInstance{Name: "svc"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := h2.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if regCalls.Load() != 0 || deregCalls.Load() != 0 || h2.Ready() {
		t.Fatalf("reg=%d dereg=%d ready=%v", regCalls.Load(), deregCalls.Load(), h2.Ready())
	}

	// Closed sigCh must not trigger immediate shutdown.
	sigCh := make(chan os.Signal)
	close(sigCh)
	ctx3, cancel3 := context.WithCancel(t.Context())
	h3, err := host.New(host.WithSignalChannel(sigCh))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h3.Run(ctx3) }()
	select {
	case err := <-done:
		t.Fatalf("closed sigCh terminated Host.Run prematurely: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	cancel3()
	if err := <-done; err != nil {
		t.Fatalf("Host.Run after cancel: %v", err)
	}
}

type deregTrackingRegistry struct {
	regCalls, deregCalls *atomic.Int32
}

func (r *deregTrackingRegistry) Register(context.Context, spi.ServiceInstance) error {
	r.regCalls.Add(1)
	return nil
}

func (r *deregTrackingRegistry) Deregister(context.Context, spi.ServiceInstance) error {
	r.deregCalls.Add(1)
	return nil
}

func TestHostUnexpectedNilServeAndStopGraceAndOptions(t *testing.T) {
	// Unexpected nil return from Serve while compCtx is still live must error.
	tr := &fakeTransport{name: "bad", role: host.RoleEntry, serveFn: func(context.Context) error { return nil }}
	h, err := host.New(host.WithTransports(tr))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Run(t.Context()); err == nil {
		t.Fatal("expected error for unexpected nil Serve exit")
	}

	// When serveWG.Wait() exhausts drainCtx, OnStop still gets a bounded unexpired grace ctx.
	release := make(chan struct{})
	defer close(release)
	var stopErr error
	comp := &fakeComponent{name: "db", stopFn: func(ctx context.Context) error {
		stopErr = ctx.Err()
		return nil
	}}
	hung := &fakeTransport{name: "hung", role: host.RoleEntry, serveFn: func(context.Context) error {
		<-release
		return nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	h2, err := host.New(
		host.WithComponents(comp),
		host.WithTransports(hung),
		host.WithShutdownTimeout(50*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if err := h2.Run(ctx); err == nil {
		t.Fatal("expected wait serve timeout error")
	}
	if stopErr != nil {
		t.Fatalf("OnStop received expired ctx: %v", stopErr)
	}

	// WithHealthOptions keeps auto-registered component probes; WithRegistry clones Endpoints.
	var probeCalls atomic.Int32
	hc := &fakeComponent{name: "cache", healthFn: func(context.Context) error {
		probeCalls.Add(1)
		return nil
	}}
	eps := []string{"http://orig:80"}
	reg := &fakeRegistry{log: new(eventLog)}
	h3, err := host.New(
		host.WithComponents(hc),
		host.WithHealthOptions(host.WithCacheWindow(0)),
		host.WithRegistry(reg, spi.ServiceInstance{Name: "svc", Endpoints: eps}),
	)
	if err != nil {
		t.Fatal(err)
	}
	eps[0] = "http://mutated:80"
	ctx3, cancel3 := context.WithCancel(t.Context())
	reg.onRegister = cancel3
	if err := h3.Run(ctx3); err != nil {
		t.Fatal(err)
	}
	if probeCalls.Load() != 1 || !slices.Equal(reg.registered.Endpoints, []string{"http://orig:80"}) {
		t.Fatalf("probes=%d endpoints=%v", probeCalls.Load(), reg.registered.Endpoints)
	}
}

func TestHealthInFlightGuardAndWorkerNilChecks(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	stuck := &fakeComponent{name: "stuck", healthFn: func(context.Context) error {
		calls.Add(1)
		<-release
		return nil
	}}
	hr, err := host.NewHealthRunner(
		host.WithHealthComponents(stuck),
		host.WithProbeTimeout(30*time.Millisecond),
		host.WithCacheWindow(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	if rep := hr.Check(nil); rep.Ready || rep.Status != "degraded" {
		t.Fatalf("Check(nil) = %+v", rep)
	}
	if rep := hr.Check(t.Context()); rep.Ready {
		t.Fatalf("expected degraded on timeout")
	}
	if rep := hr.Check(t.Context()); rep.Ready {
		t.Fatalf("expected degraded while probe in flight")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("in-flight guard leaked duplicate probe calls: %d", got)
	}

	w, err := host.NewWorkerTransport(
		host.WithWorkerName("w"),
		host.WithWorkerRun(func(context.Context, <-chan struct{}) error { panic("boom") }),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(nil); err == nil {
		t.Fatal("expected error for Serve(nil)")
	}
	if err := w.Drain(nil); err == nil {
		t.Fatal("expected error for Drain(nil)")
	}
	if err := w.Serve(t.Context()); err == nil || len(err.Error()) > 120 {
		t.Fatalf("panic error should omit full stack trace, got: %v", err)
	}
}
