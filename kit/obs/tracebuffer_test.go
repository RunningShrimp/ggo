package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func buffer(t *testing.T, opts ...TraceBufferOption) *TraceBuffer {
	t.Helper()
	b, err := NewTraceBuffer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAdminTraceBufferDualGateFailClosed(t *testing.T) {
	b := buffer(t)
	for range 230 {
		b.Record(SpanRecord{Name: "get", Route: "/orders", StatusCode: 500, TraceID: "ab", DurationMs: 30})
	}
	for _, tc := range []struct {
		env, host          string
		public, reject, on bool
	}{
		{"", "127.0.0.1", false, false, false}, {"true", "localhost", false, false, false},
		{"1", "127.0.0.1", false, false, true}, {"1", "[::1]", false, false, true}, {"1", "localhost", false, false, true},
		{"1", "LOCALHOST", false, false, true}, {"1", "127.0.0.2", false, false, true},
		{"1", "192.168.0.1", false, true, false}, {"1", "10.0.0.1", false, true, false}, {"1", "0.0.0.0", true, true, false},
		{"1", "127.0.0.1", true, true, false},
	} {
		t.Run(tc.env+tc.host, func(t *testing.T) {
			t.Setenv("GGO_DEV_TRACE_INSPECT", tc.env)
			var logs bytes.Buffer
			a, err := NewAdminServer(WithAdminAddr(tc.host+":0"), WithTraceBuffer(b), WithAllowPublicAdminBind(tc.public), WithAdminLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if tc.reject {
				if err == nil {
					t.Fatal("unsafe bind")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			query := func(method, args string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				a.srv.Handler.ServeHTTP(w, httptest.NewRequest(method, "/debug/traces"+args, nil))
				return w
			}
			w := query("GET", "")
			if !tc.on {
				if w.Code != 404 || strings.Count(logs.String(), "WARN") != 1 {
					t.Fatalf("unlocked %d %q", w.Code, logs.String())
				}
				return
			}
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal(w)
			}
			for q, n := range map[string]int{"": 50, "?limit=999": 200, "?trace_id=ab&route=/orders&status_gte=500&min_latency_ms=29&limit=2": 2, "?trace_id=cd": 0, "?route=/other": 0, "?min_latency_ms=31": 0, "?status_gte=501": 0} {
				var got TraceQueryResult
				r := query("GET", q)
				if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || r.Code != 200 || len(got.Spans) != n {
					t.Fatalf("%s: %d %d %v", q, r.Code, len(got.Spans), err)
				}
			}
			for _, method := range []string{"POST", "HEAD", "PUT"} {
				if query(method, "").Code != 405 {
					t.Fatal(method)
				}
			}
		})
	}
	t.Setenv("GGO_DEV_TRACE_INSPECT", "1")
	a, err := NewAdminServer()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.srv.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/debug/traces", nil))
	if w.Code != 404 {
		t.Fatal(w)
	}
}

func TestTraceBufferRedactsSecretsAndBearer(t *testing.T) {
	b := buffer(t, WithTraceBufferSensitiveKeys("internal"))
	secret := "DO-NOT-COPY"
	attrs := map[string]any{"Authorization": secret, "cookie": secret, "Internal": secret, "api-key": secret, "url": "https://localhost/?secret=" + secret, "response": "upstream Bearer " + secret, "ok": "safe", "object": map[string]any{"password": secret}, "large": strings.Repeat("x", 4096)}
	b.Record(SpanRecord{Name: "Bearer " + secret, Service: "cookie=" + secret, Route: "/a?token=" + secret, StatusMsg: "auth denied: Bearer " + secret, Attributes: attrs})
	if attrs["cookie"] != secret {
		t.Fatal("mutated input")
	}
	attrs["ok"] = "changed"
	if bytes.Contains(b.slots[b.head].raw, []byte(secret)) {
		t.Fatal("unredacted credential stored in buffer")
	}
	got := b.Query(TraceQuery{})
	if len(got.Spans) != 1 {
		t.Fatal(got)
	}
	raw, err := json.Marshal(got)
	if err != nil || bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, bytes.Repeat([]byte("x"), 513)) || got.Spans[0].Attributes["ok"] != "safe" || got.Spans[0].StatusMsg != "[REDACTED]" {
		t.Fatalf("unexpected snapshot %s", raw)
	}
	got.Spans[0].Attributes["ok"] = "changed"
	if b.Query(TraceQuery{}).Spans[0].Attributes["ok"] != "safe" {
		t.Fatal("query aliases buffer")
	}
}
func TestTraceBufferBoundedEvictionAndRace(t *testing.T) {
	for _, o := range []TraceBufferOption{nil, WithTraceBufferMaxBytes(0), WithTraceBufferMaxSpans(-1), WithTraceBufferTTL(0)} {
		if _, err := NewTraceBuffer(o); err == nil {
			t.Fatal("invalid option")
		}
	}
	b := buffer(t, WithTraceBufferMaxSpans(8))
	attrs := map[string]any{}
	for i := range 70 {
		attrs[fmt.Sprint(i)] = i
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				b.Record(SpanRecord{Attributes: attrs})
				_ = b.Query(TraceQuery{Limit: 1})
			}
		})
	}
	wg.Wait()
	res := b.Query(TraceQuery{})
	if len(res.Spans) != 8 || res.Total != 8 || res.Dropped != 392 || len(res.Spans[0].Attributes) > 32 {
		t.Fatal(res)
	}
	b = buffer(t, WithTraceBufferMaxBytes(300))
	for _, name := range []string{"old", "new"} {
		b.Record(SpanRecord{Name: name, Route: strings.Repeat("a", 100)})
	}
	b.Record(SpanRecord{Name: strings.Repeat("a", 5000)})
	if got := b.Query(TraceQuery{}); len(got.Spans) != 1 || got.Spans[0].Name != "new" || got.Dropped != 2 {
		t.Fatal(got)
	}
}
func TestTraceBufferTTLAndDroppedCounter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := buffer(t, WithTraceBufferTTL(10*time.Millisecond))
		b.Record(SpanRecord{Name: "expire"})
		time.Sleep(20 * time.Millisecond)
		for range 2 {
			if got := b.Query(TraceQuery{}); got.Total != 0 || got.Dropped != 1 {
				t.Fatal(got)
			}
		}
		b.Record(SpanRecord{Name: "old"})
		time.Sleep(20 * time.Millisecond)
		b.Record(SpanRecord{Name: "fresh"})
		if got := b.Query(TraceQuery{}); got.Dropped != 2 || got.Total != 1 {
			t.Fatal(got)
		}
	})
}

func TestTraceBufferValidationNonFiniteAllocAndAdminGuards(t *testing.T) {
	if _, err := NewAdminServer(WithAdminName("")); err == nil {
		t.Fatal("expected empty admin name to fail")
	}
	a, err := NewAdminServer(WithAdminAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Bind(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.ln.Close() }()
	if _, err := a.Bind(context.Background()); err == nil {
		t.Fatal("expected double Bind to fail")
	}

	b := buffer(t, WithTraceBufferMaxSpans(1_000_000), WithTraceBufferMaxBytes(4096))
	if cap(b.slots) > 64 {
		t.Fatalf("slots over-allocated: cap=%d", cap(b.slots))
	}
	b.Record(SpanRecord{
		Name:       "non-finite",
		DurationMs: math.NaN(),
		Attributes: map[string]any{"ok": 42, "nan64": math.NaN(), "inf64": math.Inf(1), "nan32": float32(math.NaN())},
	})
	res := b.Query(TraceQuery{Limit: -5})
	if len(res.Spans) != 1 || res.Spans[0].Attributes["ok"] != float64(42) || res.Dropped != 0 {
		t.Fatalf("non-finite span dropped or corrupted: %+v", res)
	}
	h := b.Handler()
	for _, q := range []string{"?limit=abc", "?limit=-1", "?status_gte=bad", "?status_gte=-1", "?min_latency_ms=NaN", "?min_latency_ms=Inf", "?min_latency_ms=-1"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/debug/traces"+q, nil))
		if w.Code != 400 {
			t.Fatalf("%s status = %d, want 400", q, w.Code)
		}
	}
}
