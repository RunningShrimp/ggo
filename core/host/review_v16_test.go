package host_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestHostCanceledStartupDoesNotRegister(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	registered := false
	reg := &fakeRegistry{log: new(eventLog), onRegister: func() { registered = true }}
	h, err := host.New(host.WithRegistry(reg, spi.ServiceInstance{Name: "svc"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if registered || h.Ready() {
		t.Fatal("canceled host registered or marked ready")
	}
}

func TestHostRejectsInvalidRoleAndDuplicateHealth(t *testing.T) {
	if _, err := host.New(host.WithTransports(&fakeTransport{name: "bad", role: host.TransportRole(99)})); err == nil {
		t.Fatal("expected error for invalid TransportRole")
	}
	a := &fakeComponent{name: "db"}
	b := &fakeComponent{name: "db"}
	if _, err := host.NewHealthRunner(host.WithHealthComponents(a, b)); err == nil {
		t.Fatal("expected error for duplicate health probe name")
	}
}

func TestHostHTTPBindRollbackClosesListenerAndSSEDrainCancels(t *testing.T) {
	s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithWriteTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	addr, err := s.Bind(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bind(t.Context()); err == nil {
		t.Fatal("expected error on double Bind")
	}
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Listener must be closed on Bind rollback before Serve.
	s2, err := httpx.New(httpx.WithAddr(addr.Addr))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Bind(t.Context()); err != nil {
		t.Fatalf("listener leaked after Drain rollback: %v", err)
	}
	_ = s2.Drain(t.Context())

	// SSE handler must see context cancellation when Drain times out.
	s3, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithWriteTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	sseDone := make(chan error, 1)
	s3.Mount("/sse/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		sseDone <- httpx.WriteSSE(r.Context(), w, make(chan httpx.SSEEvent))
	}), httpx.Public())
	a3, err := s3.Bind(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = s3.Serve(ctx) }()
	go func() {
		resp, err := http.Get("http://" + a3.Addr + "/sse/")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not start")
	}
	dctx, dcancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer dcancel()
	_ = s3.Drain(dctx)
	select {
	case err := <-sseDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected SSE context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SSE goroutine leaked after Drain timeout")
	}
	_ = contract.ClearPrincipal(nil)
}
