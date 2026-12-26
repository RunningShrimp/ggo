package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

func TestNewLoggerRequiresService(t *testing.T) {
	if _, err := NewLogger(); err == nil {
		t.Fatal("missing ServiceName must fail")
	}
}

func TestLoggerRedactsSensitiveKeys(t *testing.T) {
	var buf bytes.Buffer
	log, err := NewLogger(WithServiceName("svc"), WithEnv("prod"), WithWriter(&buf))
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	log.InfoContext(context.Background(), "login",
		"name", "alice", "password", "hunter2", "credit_card", "4111111111111111")
	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("log line not JSON: %v (%q)", err, buf.String())
	}
	if entry["password"] != "[REDACTED]" || entry["credit_card"] != "[REDACTED]" {
		t.Fatalf("sensitive keys leaked: %v", entry)
	}
	if entry["name"] != "alice" {
		t.Fatalf("non-sensitive attr lost: %v", entry)
	}
	if entry["service"] != "svc" {
		t.Fatalf("service attr missing: %v", entry)
	}
}

func TestLoggerInjectsTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	log, _ := NewLogger(WithServiceName("svc"), WithWriter(&buf))
	ctx, span := StartSpan(context.Background(), "op")
	log.InfoContext(ctx, "working", "k", "v")
	var entry map[string]any
	_ = json.Unmarshal(buf.Bytes(), &entry)
	if entry["trace_id"] != span.TraceID || entry["span_id"] != span.SpanID {
		t.Fatalf("trace attrs missing: %v (span %+v)", entry, span)
	}
}

func TestParseTraceparent(t *testing.T) {
	valid := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	traceID, spanID, ok := parseTraceparent(valid)
	if !ok || traceID != "4bf92f3577b34da6a3ce929d0e0e4736" || spanID != "00f067aa0ba902b7" {
		t.Fatalf("parse valid failed: %q %q %v", traceID, spanID, ok)
	}
	for _, bad := range []string{
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7",    // 3 parts
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", // zero trace
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-xx", // bad flags
		"zz-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", // bad version
	} {
		if _, _, ok := parseTraceparent(bad); ok {
			t.Fatalf("accepted invalid traceparent %q", bad)
		}
	}
}

func TestTraceMiddlewarePropagates(t *testing.T) {
	upstream := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	var gotTrace, gotSpan, gotReqID string
	h := TraceMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		span := SpanFromContext(r.Context())
		gotTrace, gotSpan = span.TraceID, span.SpanID
		gotReqID = requestIDFrom(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/orders", nil)
	req.Header.Set("traceparent", upstream)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if gotTrace != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace id = %q", gotTrace)
	}
	if gotSpan == "00f067aa0ba902b7" || len(gotSpan) != 16 {
		t.Fatalf("span id = %q (want fresh 16-hex)", gotSpan)
	}
	if gotReqID == "" {
		t.Fatal("request id missing")
	}
	respTP := rec.Header().Get("traceparent")
	if !strings.HasPrefix(respTP, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("response traceparent = %q", respTP)
	}
	// 无上游：自生成 trace id
	req2 := httptest.NewRequest(http.MethodGet, "/x", nil)
	h.ServeHTTP(httptest.NewRecorder(), req2)
}

type okChecker struct{}

func (okChecker) Health(context.Context) error { return nil }

type slowChecker struct{}

func (slowChecker) Health(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAdminServerEndpoints(t *testing.T) {
	reg := NewRegistry()
	reg.Counter("ggo_test_total", "test counter", "method", "route", "status_class").Inc("GET", "/r", "2xx")
	reg.Gauge("ggo_test_gauge", "test gauge", "route").Set(3, "/r")
	reg.Histogram("ggo_test_seconds", "test hist", []float64{0.1, 1}, "method", "route").Observe(0.5, "GET", "/r")

	admin, err := NewAdminServer(
		WithAddr("127.0.0.1:0"),
		WithCheckers(map[string]core.HealthChecker{"ok": okChecker{}, "slow": slowChecker{}}),
		WithRegistry(reg),
	)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}

	healthz := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w1 := httptest.NewRecorder()
	admin.srv.Handler.ServeHTTP(w1, healthz)
	if w1.Code != http.StatusOK || w1.Body.String() != "ok" {
		t.Fatalf("healthz = %d %q", w1.Code, w1.Body.String())
	}

	readyz := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	w2 := httptest.NewRecorder()
	start := time.Now()
	admin.srv.Handler.ServeHTTP(w2, readyz)
	if w2.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz = %d, want 503", w2.Code)
	}
	if !strings.Contains(w2.Body.String(), "[-] slow") {
		t.Fatalf("readyz body missing failed probe: %q", w2.Body.String())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("probe timeout cap broken: %s", elapsed)
	}

	metrics := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w3 := httptest.NewRecorder()
	admin.srv.Handler.ServeHTTP(w3, metrics)
	body := w3.Body.String()
	for _, want := range []string{
		"# TYPE ggo_test_total counter",
		`ggo_test_total{method="GET",route="/r",status_class="2xx"} 1`,
		`ggo_test_gauge{route="/r"} 3`,
		`ggo_test_seconds_bucket{method="GET",route="/r",le="1"} 1`,
		`ggo_test_seconds_bucket{method="GET",route="/r",le="+Inf"} 1`,
		`ggo_test_seconds_count{method="GET",route="/r"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q\n%s", want, body)
		}
	}

	pprof := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	w4 := httptest.NewRecorder()
	admin.srv.Handler.ServeHTTP(w4, pprof)
	if w4.Code == http.StatusOK {
		t.Fatal("pprof must be disabled by default")
	}
}

func TestHTTPMetricsMiddleware(t *testing.T) {
	reg := NewRegistry()
	mw, err := HTTPMetricsMiddleware(HTTPMetricsConfig{
		Registry: reg,
		Route:    func(*http.Request) string { return "/orders/{id}" },
	})
	if err != nil {
		t.Fatalf("HTTPMetricsMiddleware: %v", err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot) // 4xx
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/9", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/9", nil))

	out := reg.RenderMetrics()
	if !strings.Contains(out, `ggo_http_requests_total{method="GET",route="/orders/{id}",status_class="4xx"} 2`) {
		t.Fatalf("counter missing:\n%s", out)
	}
	if !strings.Contains(out, `ggo_http_inflight_requests{route="/orders/{id}"} 0`) {
		t.Fatalf("inflight gauge must return to 0:\n%s", out)
	}
	if _, err := HTTPMetricsMiddleware(HTTPMetricsConfig{}); err == nil {
		t.Fatal("nil registry must be rejected")
	}
}

func TestInflightAfterPanic(t *testing.T) {
	reg := NewRegistry()
	metrics, err := HTTPMetricsMiddleware(HTTPMetricsConfig{Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	app, err := core.NewApp(core.WithMiddleware(metrics, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("abort") })
	}))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/panic", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(reg.RenderMetrics(), `ggo_http_inflight_requests{route="UNMATCHED"} 0`) {
		t.Fatal("panic did not finish the in-flight request")
	}
}

type panicChecker struct{}

func (panicChecker) Health(context.Context) error { panic("secret-db-password-boom") }

func TestAdminReadyzRecoversPanic(t *testing.T) {
	var logBuf bytes.Buffer
	logger, err := NewLogger(WithServiceName("admin-test"), WithWriter(&logBuf))
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	admin, err := NewAdminServer(
		WithAddr("127.0.0.1:0"),
		WithLogger(logger),
		WithCheckers(map[string]core.HealthChecker{"ok": okChecker{}, "boom": panicChecker{}}),
	)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	admin.srv.Handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with panicking checker = %d, want 503", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "[-] boom") || !strings.Contains(body, "[+] ok") {
		t.Fatalf("unexpected readyz body: %q", body)
	}
	if strings.Contains(body, "secret-db-password-boom") {
		t.Fatalf("panic value leaked into response body: %q", body)
	}
	if !strings.Contains(logBuf.String(), "readyz probe panicked") {
		t.Fatalf("expected panic log entry, got: %q", logBuf.String())
	}

	// 验证管理面 http.Server 具备完整超时保护。
	if admin.srv.ReadHeaderTimeout <= 0 || admin.srv.ReadTimeout <= 0 ||
		admin.srv.WriteTimeout <= 0 || admin.srv.IdleTimeout <= 0 || admin.srv.MaxHeaderBytes <= 0 {
		t.Fatalf("incomplete admin server timeouts: ReadHeader=%s Read=%s Write=%s Idle=%s MaxHeader=%d",
			admin.srv.ReadHeaderTimeout, admin.srv.ReadTimeout, admin.srv.WriteTimeout,
			admin.srv.IdleTimeout, admin.srv.MaxHeaderBytes)
	}

	// 验证 statusWriter.Unwrap 透传底层 ResponseWriter。
	base := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: base, status: http.StatusOK}
	if sw.Unwrap() != base {
		t.Fatal("statusWriter.Unwrap did not return underlying ResponseWriter")
	}
}
