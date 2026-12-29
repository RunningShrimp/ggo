package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/contrib/obs/otel/oteltest"
	"github.com/RunningShrimp/ggo/testkit"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestEvalT11aTracePropagation(t *testing.T) {
	makeService := func(name, target string) (string, *tracetest.SpanRecorder) {
		rec := tracetest.NewSpanRecorder()
		p, err := otelobs.NewProvider(t.Context(), otelobs.WithServiceName(name), otelobs.WithSpanProcessor(rec))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := p.OnStop(context.Background()); err != nil {
				t.Error(err)
			}
		})
		svc, err := service(name, "127.0.0.1:0", target, p, func(_ context.Context, sku string) (int, error) {
			if sku != "tea + mint" {
				t.Error(sku)
			}
			return 5, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(svc)
		t.Cleanup(srv.Close)
		return srv.URL, rec
	}
	stock, down := makeService("inventory-svc", "")
	orders, up := makeService("order-svc", stock)
	if os.Getenv("GGO_EVAL_PROBE") == "1" {
		runProbe(t, map[string]string{
			"method": "POST",
			"url":    orders + "/v1/orders",
			"body":   `{"sku":"tea + mint","quantity":5}`,
		})
		return
	}
	client := &http.Client{Timeout: 3 * time.Second}
	filterTrace := func(rec *tracetest.SpanRecorder, id string) []testkit.RecordedSpan {
		var out []testkit.RecordedSpan
		for _, sp := range oteltest.RecordedSpans(rec) {
			if sp.TraceID == id {
				out = append(out, sp)
			}
		}
		return out
	}
	hasServiceName := func(rec *tracetest.SpanRecorder, id, want string) bool {
		for _, sp := range rec.Ended() {
			if sp.SpanContext().TraceID().String() != id {
				continue
			}
			for _, attr := range sp.Resource().Attributes() {
				if string(attr.Key) == "service.name" && attr.Value.AsString() == want {
					return true
				}
			}
		}
		return false
	}
	for _, id := range []string{"4bf92f3577b34da6a3ce929d0e0e4736", "abcdef1234567890abcdef1234567890"} {
		body := `{"sku":"tea + mint","quantity":5}`
		req, err := http.NewRequestWithContext(t.Context(), "POST", orders+"/v1/orders", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Traceparent", "00-"+id+"-00f067aa0ba902b7-01")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out result
		err = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != 201 || !out.Accepted {
			t.Fatalf("order: %v %+v %d", err, out, resp.StatusCode)
		}
		a, b := filterTrace(up, id), filterTrace(down, id)
		linked := len(a) == 2 && len(b) == 1 && hasServiceName(down, id, "inventory-svc")
		if linked {
			server, clientSpan := a[1], a[0]
			if server.Attributes["http.route"] != "/v1/orders" {
				server, clientSpan = a[0], a[1]
			}
			linked = server.ParentID == "00f067aa0ba902b7" &&
				clientSpan.ParentID == server.SpanID &&
				b[0].ParentID == clientSpan.SpanID &&
				b[0].TraceID == id
		}
		if !linked {
			t.Fatalf("inventory trace was not linked: order=%d inventory=%d", len(a), len(b))
		}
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
