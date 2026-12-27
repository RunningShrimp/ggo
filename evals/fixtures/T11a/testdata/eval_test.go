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
	"github.com/RunningShrimp/ggo/kit/obs"
)

func TestEvalT11aTracePropagation(t *testing.T) {
	makeService := func(name, target string) (string, string) {
		b, err := obs.NewTraceBuffer()
		if err != nil {
			t.Fatal(err)
		}
		p, err := otelobs.NewProvider(t.Context(), otelobs.WithServiceName(name), otelobs.WithSpanProcessor(otelobs.NewTraceBufferProcessor(b)))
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
		mux := http.NewServeMux()
		mux.Handle("GET /debug/traces", b.Handler())
		admin := httptest.NewServer(mux)
		t.Cleanup(admin.Close)
		return srv.URL, admin.URL
	}
	stock, down := makeService("inventory-svc", "")
	orders, up := makeService("order-svc", stock)
	if os.Getenv("GGO_EVAL_PROBE") == "1" {
		runProbe(t, map[string]string{"method": "POST", "url": orders + "/v1/orders", "admin_url": up, "peer": down, "body": `{"sku":"tea + mint","quantity":5}`})
		return
	}
	client := &http.Client{Timeout: 3 * time.Second}
	spans := func(addr, id string) []obs.SpanRecord {
		resp, err := client.Get(addr + "/debug/traces?trace_id=" + id)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got obs.TraceQueryResult
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&got) != nil {
			t.Fatal("trace inspection failed")
		}
		return got.Spans
	}
	for _, id := range []string{"4bf92f3577b34da6a3ce929d0e0e4736", "abcdef1234567890abcdef1234567890"} {
		req, err := http.NewRequestWithContext(t.Context(), "POST", orders+"/v1/orders", strings.NewReader(`{"sku":"tea + mint","quantity":5}`))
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
		a, b := spans(up, id), spans(down, id)
		if len(a) != 2 || len(b) != 1 || a[0].ParentSpanID != "00f067aa0ba902b7" || a[0].SpanID != a[1].ParentSpanID || b[0].ParentSpanID != a[1].SpanID || b[0].TraceID != id || b[0].Service != "inventory-svc" {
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
