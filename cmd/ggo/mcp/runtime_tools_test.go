package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

func TestTraceInspectStructuredTruncation(t *testing.T) {
	var disabled atomic.Bool
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if disabled.Load() {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/debug/traces" || q.Get("route") != "/v1/orders/{id}" || q.Get("status_gte") != "500" || q.Get("min_latency_ms") != "2.5" || q.Get("limit") != "80" {
			t.Errorf("unexpected query %s", r.URL)
		}
		spans := make([]map[string]string, 80)
		for i := range spans {
			spans[i] = map[string]string{"name": strings.Repeat("慢", 24), "trace_id": "abcd"}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"total": 80, "dropped": 12, "spans": spans}); err != nil {
			t.Error(err)
		}
	}))
	defer admin.Close()
	t.Setenv("GGO_DEV_ADMIN_ADDR", admin.URL)
	s := connect(t, WithRoot(t.TempDir()), WithMaxChars(900))
	text, failed := callText(t, s, "ggo_trace_inspect", map[string]any{"route": "/v1/orders/{id}", "status_gte": 500, "min_latency_ms": 2.5, "limit": 80})
	var out struct {
		Total, Dropped int
		Truncated      bool
		Spans          []map[string]any
	}
	if failed || len(text) > 900 || json.Unmarshal([]byte(text), &out) != nil || !out.Truncated || out.Total != 80 || out.Dropped != 12 || len(out.Spans) == 0 || len(out.Spans) >= 80 {
		t.Fatalf("invalid response %s", text)
	}
	disabled.Store(true)
	text, failed = callText(t, s, "ggo_trace_inspect", map[string]any{})
	if !failed || !strings.Contains(text, "GGO_DEV_TRACE_INSPECT") || !strings.Contains(text, "ggo dev") {
		t.Fatalf("missing enablement instructions %s", text)
	}
}

func TestSmokeCallBlocksSSRFVectors(t *testing.T) {
	for _, bad := range []string{"http://169.254.169.254/", "http://[::ffff:169.254.169.254]/", "http://[::ffff:127.0.0.1]/", "file:///tmp/test", "gopher://localhost", "http://a@localhost", "http://localhost.example", "http://0.0.0.0", "http://[::]", "http://192.168.0.1", "http://10.0.0.2", "http://127.0.0.2", "http://localhost:0", "http://[::1%25lo0]"} {
		if _, err := validateLoopbackURL(bad, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, badAdmin := range []string{"https://localhost", "http://127.0.0.1:9091/?", "http://127.0.0.1:9091/debug"} {
		if _, err := validateLoopbackURL(badAdmin, true); err == nil {
			t.Errorf("accepted admin URL %q", badAdmin)
		}
	}
	for _, ok := range []string{"http://127.0.0.1", "https://[::1]:443", "http://LOCALHOST.:80"} {
		if _, err := validateLoopbackURL(ok, false); err != nil {
			t.Errorf("rejected %s: %v", ok, err)
		}
	}
	var extra, sent atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { extra.Add(1) }))
	defer sink.Close()
	t.Setenv("HTTP_PROXY", sink.URL)
	t.Setenv("ALL_PROXY", sink.URL)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		http.Redirect(w, r, sink.URL, http.StatusFound)
	}))
	defer server.Close()
	s := connect(t, WithRoot(t.TempDir()))
	for _, args := range []map[string]any{
		{"method": "TRACE"}, {"headers": map[string]string{"hOsT": "localhost"}}, {"headers": map[string]string{"x-FORWARDED-for": "other"}},
		{"headers": map[string]string{"Forwarded": "for=1.2.3.4"}}, {"headers": map[string]string{"X-Real-IP": "1.2.3.4"}},
		{"headers": map[string]string{"X-Forwarded-Host": "evil"}}, {"headers": map[string]string{"X-Forwarded-Proto": "https"}},
		{"headers": map[string]string{"Tracestate": "a=b"}}, {"headers": map[string]string{"Baggage": "k=v"}},
		{"snapshot": "../outside.json"}, {"admin_url": "https://localhost"},
	} {
		args["url"] = server.URL
		if args["method"] == nil {
			args["method"] = "GET"
		}
		if text, failed := callText(t, s, "ggo_smoke_call", args); !failed {
			t.Errorf("accepted %v: %s", args, text)
		}
	}
	if sent.Load() != 0 {
		t.Fatal("invalid input sent a request")
	}
	text, failed := callText(t, s, "ggo_smoke_call", map[string]any{"url": strings.Replace(server.URL, "127.0.0.1", "LOCALHOST.", 1), "method": "GET", "fetch_traces": false})
	var out struct{ Status int }
	if failed || json.Unmarshal([]byte(text), &out) != nil || out.Status != 302 || extra.Load() != 0 || sent.Load() != 1 {
		t.Fatalf("proxy or redirect followed %s, calls=%d extras=%d", text, sent.Load(), extra.Load())
	}
}

func TestSmokeCallResponseContractAndCorrelation(t *testing.T) {
	root := t.TempDir()
	snapshot := `{"openapi":"3.1.0","paths":{"/orders/{id}":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Order"}}}}}}}},"components":{"schemas":{"Order":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}`
	if err := os.WriteFile(filepath.Join(root, "orders.json"), []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	var trace atomic.Value
	var attempts atomic.Int32
	tp := regexp.MustCompile("^00-([0-9a-f]{32})-[0-9a-f]{16}-01$")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if r.URL.Path == "/debug/traces" {
			if r.URL.Query().Get("trace_id") != trace.Load() {
				t.Error("trace mismatch")
			}
			if attempts.Add(1) == 1 {
				_, _ = fmt.Fprint(w, `{"total":0,"spans":[]}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"total":1,"spans":[{"name":"read","trace_id":%q}]}`, trace.Load())
			return
		}
		matched := tp.FindStringSubmatch(r.Header.Get("traceparent"))
		if len(matched) != 2 {
			t.Error("invalid traceparent")
			return
		}
		trace.Store(matched[1])
		switch r.URL.Path {
		case "/orders/1":
			_, _ = fmt.Fprint(w, `{"id":"1"}`)
		case "/orders/2":
			_, _ = fmt.Fprint(w, `{"name":"2"}`)
		case "/orders/3":
			w.WriteHeader(409)
		case "/orders/4":
			_, _ = fmt.Fprint(w, strings.Repeat("a", 1<<20+1))
		}
	}))
	defer server.Close()
	s := connect(t, WithRoot(root), WithMaxChars(1024))
	for i := 1; i <= 4; i++ {
		text, failed := callText(t, s, "ggo_smoke_call", map[string]any{"method": "GET", "url": fmt.Sprintf("%s/orders/%d", server.URL, i), "admin_url": server.URL, "snapshot": "orders.json"})
		var result struct {
			TraceID   string   `json:"trace_id"`
			Issues    []string `json:"contract_issues"`
			Spans     []map[string]any
			Truncated bool
		}
		if failed || len(text) > 1024 || json.Unmarshal([]byte(text), &result) != nil || result.TraceID != trace.Load() || len(result.Spans) != 1 || result.Spans[0]["trace_id"] != result.TraceID {
			t.Fatalf("case %d: %s", i, text)
		}
		if i == 1 && (len(result.Issues) != 0 || attempts.Load() != 2) || i == 2 && !strings.Contains(strings.Join(result.Issues, " "), "id") || i == 3 && !strings.Contains(strings.Join(result.Issues, " "), "409") || i == 4 && !result.Truncated {
			t.Fatalf("contract %d: %s", i, text)
		}
	}
}

func TestSmokeCallRejectsUnrelatedSpans(t *testing.T) {
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/debug/traces" {
			_, _ = fmt.Fprint(w, `{"total":1,"spans":[{"trace_id":"other","name":"unrelated"}]}`)
		}
	}))
	defer svc.Close()
	s := connect(t, WithRoot(t.TempDir()))
	text, failed := callText(t, s, "ggo_smoke_call", map[string]any{"method": "GET", "url": svc.URL, "admin_url": svc.URL})
	var report struct {
		TraceError string `json:"trace_error"`
	}
	if failed || json.Unmarshal([]byte(text), &report) != nil || report.TraceError == "" || strings.Contains(text, "unrelated") {
		t.Errorf("unexpected cross-trace data: %s", text)
	}
}

func TestSmokeCallDevPeerTrace(t *testing.T) {
	var calls atomic.Int32
	endpoint := func(name string) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/debug/traces" {
				_, _ = fmt.Fprintf(w, `{"total":1,"spans":[{"trace_id":%q,"service":%q}]}`, r.URL.Query().Get("trace_id"), name)
			} else {
				calls.Add(1)
			}
		}))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	a, b := endpoint("order-svc"), endpoint("inventory-svc")
	t.Setenv("GGO_DEV_TRACE_PEERS", b+", ,"+b+","+strings.TrimPrefix(a, "http://"))
	s := connect(t, WithRoot(t.TempDir()))
	args := map[string]any{"method": "GET", "url": a, "admin_url": a}
	text, failed := callText(t, s, "ggo_smoke_call", args)
	var peerOut struct{ Spans []map[string]any }
	if failed || json.Unmarshal([]byte(text), &peerOut) != nil || !strings.Contains(text, "order-svc") || !strings.Contains(text, "inventory-svc") || len(peerOut.Spans) != 2 {
		t.Fatalf("expected 2 deduplicated peer spans %s", text)
	}
	t.Setenv("GGO_DEV_TRACE_PEERS", "http://example.invalid")
	if _, failed = callText(t, s, "ggo_smoke_call", args); !failed || calls.Load() != 1 {
		t.Fatal("must validate every peer before sending the request")
	}
}

func TestCheckResponseRootAndTypeBeforeRequired(t *testing.T) {
	root := t.TempDir()
	snap := `{"openapi":"3.1.0","paths":{"/":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}}}}}}`
	if err := os.WriteFile(filepath.Join(root, "root.json"), []byte(snap), 0600); err != nil {
		t.Fatal(err)
	}
	doc, _, _, err := contract.Load("root.json", contract.LoadOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.CheckResponse("GET", "", 200, "application/json", []byte(`["not","obj"]`)); err == nil || !strings.Contains(err.Error(), "unexpected top-level JSON type") {
		t.Fatalf("expected type error before required field check on root path, got %v", err)
	}
}
