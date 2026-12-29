package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/httpx"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	_ "modernc.org/sqlite"
)

func TestEvalT13aQueryCount(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE summary_orders(id INTEGER PRIMARY KEY, tenant TEXT, sku TEXT);
 INSERT INTO summary_orders VALUES (6,'north','coffee'), (2,'north','tea'), (4,'south','secret'), (9,'north','milk');`); err != nil {
		t.Fatal(err)
	}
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
	s, err := httpx.New(httpx.WithMiddleware(p.Middleware()), httpx.WithTraceExtractor(p.TraceExtractor()))
	if err != nil {
		t.Fatal(err)
	}

	tracer := p.TracerProvider().Tracer("order.storage")
	query := func(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
		ctx, span := tracer.Start(ctx, "SQL order summary")
		defer span.End()
		time.Sleep(6 * time.Millisecond)
		return db.QueryContext(ctx, q, args...)
	}
	httpx.Get(s, "/v1/summary", func(ctx context.Context, _ httpx.Empty) ([]summary, error) {
		return report(ctx, query, "north")
	}, httpx.Public())

	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s)
	defer srv.Close()
	if os.Getenv("GGO_EVAL_PROBE") == "1" {
		runProbe(t, map[string]string{"method": "GET", "url": srv.URL + "/v1/summary"})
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

	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	resp := call("/v1/summary", id)
	defer resp.Body.Close()
	var got []summary
	want := []summary{{2, "tea"}, {6, "coffee"}, {9, "milk"}}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&got) != nil || !slices.Equal(got, want) {
		t.Fatalf("summary status=%d data=%+v", resp.StatusCode, got)
	}
	n := 0
	for _, span := range rec.Ended() {
		if span.Name() == "SQL order summary" &&
			span.SpanContext().TraceID().String() == id &&
			span.EndTime().Sub(span.StartTime()) >= 4*time.Millisecond &&
			span.Parent().IsValid() {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("N+1 query spans: %d, expected one query", n)
	}
	if _, err = db.Exec("DROP TABLE summary_orders"); err != nil {
		t.Fatal(err)
	}
	bad := call("/v1/summary", "abcdef1234567890abcdef1234567890")
	defer bad.Body.Close()
	if bad.StatusCode != 500 {
		t.Fatalf("database failure status=%d", bad.StatusCode)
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
