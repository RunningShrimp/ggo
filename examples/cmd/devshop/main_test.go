package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/contrib/obs/otel/oteltest"
	"github.com/RunningShrimp/ggo/testkit"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDevShopEndToEndTrace(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	makeService := func(name, url string) (*tracetest.SpanRecorder, http.Handler) {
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
		srv, err := service(name, "127.0.0.1:0", url, p, func(_ context.Context, sku string) (int, error) {
			if sku != "shrimp" {
				t.Error(sku)
			}
			return 3, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec, srv
	}
	downstream, stock := makeService("inventory-svc", "")
	inv := httptest.NewServer(stock)
	defer inv.Close()
	upstream, orders := makeService("order-svc", inv.URL)
	r := httptest.NewRequest("POST", "/v1/orders", strings.NewReader(`{"sku":"shrimp","quantity":2}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	w := httptest.NewRecorder()
	orders.ServeHTTP(w, r)

	filterTrace := func(rec *tracetest.SpanRecorder) []testkit.RecordedSpan {
		var out []testkit.RecordedSpan
		for _, sp := range oteltest.RecordedSpans(rec) {
			if sp.TraceID == trace {
				out = append(out, sp)
			}
		}
		return out
	}
	a, b := filterTrace(upstream), filterTrace(downstream)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"accepted":true`) || len(a) != 2 || len(b) != 1 {
		t.Fatalf("HTTP %d %q spans %+v %+v", w.Code, w.Body.String(), a, b)
	}
	if a[1].Attributes["http.route"] != "/v1/orders" || a[0].ParentID != a[1].SpanID || b[0].ParentID != a[0].SpanID {
		t.Fatalf("unexpected span hierarchy upstream=%+v downstream=%+v", a, b)
	}
}
