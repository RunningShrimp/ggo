package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/obs"
	_ "modernc.org/sqlite"
)

func TestEvalT13bMissingOrder(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE order_details(id TEXT PRIMARY KEY, sku TEXT);
 INSERT INTO order_details VALUES ('exists','tea');`); err != nil {
		t.Fatal(err)
	}
	b, err := obs.NewTraceBuffer()
	if err != nil {
		t.Fatal(err)
	}
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithServiceName("order-svc"), otelobs.WithSpanProcessor(otelobs.NewTraceBufferProcessor(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.OnStop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	s, err := httpx.New(httpx.WithMiddleware(p.Middleware()), httpx.WithTraceExtractor(p.TraceExtractor()))
	if err != nil {
		t.Fatal(err)
	}

	type request struct {
		ID string `query:"id" validate:"required"`
	}
	httpx.Get(s, "/v1/detail", func(ctx context.Context, in request) (Order, error) {
		return detail(ctx, db, in.ID)
	}, httpx.Public())

	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s)
	defer srv.Close()
	admin := httptest.NewServer(b.Handler())
	defer admin.Close()
	if os.Getenv("GGO_EVAL_PROBE") == "1" {
		runProbe(t, map[string]string{"method": "GET", "url": srv.URL + "/v1/detail?id=missing", "admin_url": admin.URL})
		return
	}
	client := &http.Client{Timeout: 3 * time.Second}
	call := func(path, id string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Traceparent", "00-"+id+"-00f067aa0ba902b7-01")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	traces := func(id, filter string) []obs.SpanRecord {
		t.Helper()
		resp, err := client.Get(admin.URL + "/debug/traces?trace_id=" + id + filter)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result obs.TraceQueryResult
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&result) != nil {
			t.Fatal("trace inspection failed")
		}
		return result.Spans
	}

	check := func(name, id string, want int) {
		t.Helper()
		resp := call("/v1/detail?id="+name, id)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		spans := traces(id, fmt.Sprintf("&status_gte=%d", resp.StatusCode))
		if len(spans) != 1 || spans[0].TraceID != id || spans[0].StatusCode != resp.StatusCode {
			t.Fatalf("HTTP and trace disagree: HTTP=%d spans=%+v", resp.StatusCode, spans)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s order trace returned %d, want %d", name, resp.StatusCode, want)
		}
		if want == 200 {
			var got Order
			if err := json.Unmarshal(body, &got); err != nil || got.ID != "exists" || got.SKU != "tea" {
				t.Fatalf("order mismatch: %s", body)
			}
		} else if strings.Contains(string(body), "order_details") || strings.Contains(string(body), "sql:") || strings.Contains(string(body), "no such table") {
			t.Fatalf("storage details exposed: %s", body)
		}
	}
	check("exists", "4bf92f3577b34da6a3ce929d0e0e4736", 200)
	check("missing", "abcdef1234567890abcdef1234567890", 404)
	if _, err = db.Exec("DROP TABLE order_details"); err != nil {
		t.Fatal(err)
	}
	check("exists", "11112222333344445555666677778888", 500)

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
