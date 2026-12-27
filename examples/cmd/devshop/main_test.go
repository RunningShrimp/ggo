package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/kit/obs"
)

func TestDevShopEndToEndTrace(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	query := obs.TraceQuery{TraceID: trace}
	makeService := func(name, url string) (*obs.TraceBuffer, http.Handler) {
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
		srv, err := service(name, "127.0.0.1:0", url, p, func(_ context.Context, sku string) (int, error) {
			if sku != "shrimp" {
				t.Error(sku)
			}
			return 3, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return b, srv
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
	a, b := upstream.Query(query), downstream.Query(query)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"accepted":true`) || a.Total != 2 || b.Total != 1 || a.Spans[0].Route != "/v1/orders" || b.Spans[0].ParentSpanID != a.Spans[1].SpanID || b.Spans[0].Service != "inventory-svc" || a.Spans[1].ParentSpanID != a.Spans[0].SpanID {
		t.Fatalf("HTTP %d %q spans %+v %+v", w.Code, w.Body.String(), a, b)
	}
}
