package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestEvalT11bCancelInventory(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	start := sync.OnceFunc(func() { close(started) })
	stop := sync.OnceFunc(func() { close(stopped) })
	inventory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stock" || r.Header.Get("traceparent") == "" {
			t.Error("missing traced inventory call")
		}
		start()
		select {
		case <-r.Context().Done():
			stop()
		case <-time.After(1500 * time.Millisecond):
			http.Error(w, "late stock", http.StatusServiceUnavailable)
		}
	}))
	defer inventory.Close()
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithServiceName("order-svc"), otelobs.WithSpanProcessor(rec))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.OnStop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	srv, err := service("order-svc", "127.0.0.1:0", inventory.URL, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("GGO_EVAL_PROBE") == "1" {
		orders := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 400*time.Millisecond)
			defer cancel()
			srv.ServeHTTP(w, r.WithContext(ctx))
		}))
		defer orders.Close()
		runProbe(t, map[string]string{
			"method": "POST",
			"url":    orders.URL + "/v1/orders",
			"body":   `{"sku":"tea","quantity":2}`,
		})
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/orders", strings.NewReader(`{"sku":"tea","quantity":2}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	select {
	case <-started:
	default:
		t.Fatal("inventory not contacted")
	}
	select {
	case <-stopped:
	case <-time.After(400 * time.Millisecond):
		t.Fatalf("inventory request survived deadline: status=%d", w.Code)
	}
	if w.Code != 504 {
		t.Fatalf("deadline status %d", w.Code)
	}
	if len(rec.Ended()) < 2 {
		t.Fatalf("expected outbound and server spans, got %d", len(rec.Ended()))
	}
}

func runProbe(t *testing.T, request map[string]string) {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("GGO_PROBE=%s\n", data)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = os.Stdin.Read(make([]byte, 1))
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = os.Stdin.Close()
	}
}
