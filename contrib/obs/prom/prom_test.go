package promobs_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	promobs "github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/prometheus/client_golang/prometheus"
)

type denyAuth struct{}

func (denyAuth) Verify(context.Context, *http.Request) (contract.Principal, error) {
	return contract.Principal{}, errors.New("unauthorized")
}

func TestNewMetrics_OptionValidation(t *testing.T) {
	if _, err := promobs.NewMetrics(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	badBuckets := [][]float64{
		{},
		{0, 0.1},
		{-0.1, 0.5},
		{math.NaN(), 1},
		{0.1, math.Inf(1)},
		{0.5, 0.5},
		{1.0, 0.5},
	}
	for _, b := range badBuckets {
		if _, err := promobs.NewMetrics(promobs.WithBuckets(b)); err == nil {
			t.Fatalf("expected error for invalid buckets %v", b)
		}
	}
}

func TestMetrics_IsolatedRegistryAndOpenMetricsExemplar(t *testing.T) {
	defaultBefore, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	const wantTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	m, err := promobs.NewMetrics(
		promobs.WithTraceExtractor(func(context.Context) (string, string) {
			return wantTraceID, "00f067aa0ba902b7"
		}),
	)
	if err != nil {
		t.Fatalf("NewMetrics: %v", err)
	}
	defaultAfter, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(defaultAfter) != len(defaultBefore) {
		t.Fatalf("NewMetrics mutated default Prometheus registry: before=%d after=%d", len(defaultBefore), len(defaultAfter))
	}

	srv, err := httpx.New(httpx.WithPostAuthMiddleware(m.Middleware()))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/orders/{id}", func(_ context.Context, _ httpx.Empty) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	}, httpx.Public())
	srv.Raw("BREW", "/teapot", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}), httpx.Public())

	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/orders/12345", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	rr2 := httptest.NewRecorder()
	srv.ServeHTTP(rr2, httptest.NewRequest("BREW", "/teapot", nil))
	if rr2.Code != http.StatusTeapot {
		t.Fatalf("teapot status = %d", rr2.Code)
	}

	// Scrape with OpenMetrics Accept header to verify exemplars.
	scrape := httptest.NewRecorder()
	sreq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	sreq.Header.Set("Accept", "application/openmetrics-text; version=1.0.0; charset=utf-8")
	m.Handler().ServeHTTP(scrape, sreq)
	if scrape.Code != http.StatusOK {
		t.Fatalf("scrape status = %d", scrape.Code)
	}
	body := scrape.Body.String()
	for _, want := range []string{
		`http_requests_total{method="GET",route="/orders/{id}",status="200"} 1`,
		`http_requests_total{method="OTHER",route="/teapot",status="418"} 1`,
		`http_request_duration_seconds_count{method="GET",route="/orders/{id}"}`,
		`http_requests_in_flight 0`,
		`go_goroutines`,
		`trace_id="` + wantTraceID + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics output missing %q\n---\n%s", want, body)
		}
	}
	if strings.Contains(body, "/orders/12345") || strings.Contains(body, `method="BREW"`) {
		t.Fatalf("high-cardinality route or non-allowlisted method leaked into metrics:\n%s", body)
	}
}

func TestMetrics_RejectsInvalidHistogramObservations(t *testing.T) {
	m, err := promobs.NewMetrics()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.001} {
		if err := m.ObserveRequest(context.Background(), http.MethodGet, "/ok", 200, bad); err == nil {
			t.Fatalf("expected error rejecting histogram observation %v", bad)
		}
	}
	if err := m.ObserveRequest(context.Background(), http.MethodGet, "", 200, 0); err != nil {
		t.Fatalf("expected 0s observation to succeed, got %v", err)
	}
	scrape := httptest.NewRecorder()
	m.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), `route="UNMATCHED"`) {
		t.Fatalf("expected empty route to normalize to UNMATCHED:\n%s", scrape.Body.String())
	}
}

func TestWithGoCollectorsAndRegistry(t *testing.T) {
	m, err := promobs.NewMetrics(promobs.WithGoCollectors(false))
	if err != nil {
		t.Fatalf("NewMetrics: %v", err)
	}
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "custom_ops_total", Help: "ops"})
	if err := m.Registry().Register(c); err != nil {
		t.Fatalf("Registry().Register: %v", err)
	}
	c.Inc()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "custom_ops_total 1") {
		t.Fatalf("missing custom counter:\n%s", rec.Body.String())
	}
}

func TestObserveRequestSkipsInvalidUTF8TraceID(t *testing.T) {
	m, err := promobs.NewMetrics(promobs.WithTraceExtractor(func(context.Context) (string, string) {
		return "\xff\xfe", ""
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ObserveRequest(t.Context(), http.MethodGet, "/ok", 200, 0.01); err != nil {
		t.Fatalf("ObserveRequest failed: %v", err)
	}
	scrape := httptest.NewRecorder()
	sreq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	sreq.Header.Set("Accept", "application/openmetrics-text; version=1.0.0; charset=utf-8")
	m.Handler().ServeHTTP(scrape, sreq)
	if strings.Contains(scrape.Body.String(), "trace_id=") {
		t.Fatalf("invalid UTF-8 trace_id emitted as exemplar:\n%s", scrape.Body.String())
	}
}

func TestMaxRoutesOverflowInvalidUTF8RoutePanicAndPreAuth(t *testing.T) {
	if _, err := promobs.NewMetrics(promobs.WithMaxRoutes(0)); err == nil {
		t.Fatal("expected error for non-positive max routes")
	}
	m, err := promobs.NewMetrics(promobs.WithGoCollectors(false), promobs.WithMaxRoutes(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ObserveRequest(t.Context(), http.MethodGet, "/r1", 200, 0.01); err != nil {
		t.Fatal(err)
	}
	if err := m.ObserveRequest(t.Context(), http.MethodGet, "/r2", 200, 0.01); err != nil {
		t.Fatal(err)
	}
	if err := m.ObserveRequest(t.Context(), http.MethodGet, "/r3", 200, 0.01); err != nil {
		t.Fatal(err)
	}
	if err := m.ObserveRequest(t.Context(), http.MethodGet, "\xff\xfe", 200, 0.01); err != nil {
		t.Fatal(err)
	}

	// Raw panic records status 500 and decrements in_flight.
	panicMW := m.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	func() {
		defer func() { _ = recover() }()
		panicMW.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()

	scrape := httptest.NewRecorder()
	m.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	for _, want := range []string{
		`http_requests_total{method="GET",route="/r1",status="200"} 1`,
		`http_requests_total{method="GET",route="/r2",status="200"} 1`,
		`http_requests_total{method="GET",route="OVERFLOW",status="200"} 1`,
		`http_requests_total{method="GET",route="UNMATCHED",status="200"} 1`,
		`http_requests_total{method="GET",route="UNMATCHED",status="500"} 1`,
		`http_requests_in_flight 0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q\n---\n%s", want, body)
		}
	}
	if strings.Contains(body, `route="/r3"`) {
		t.Fatalf("overflow route leaked:\n%s", body)
	}

	// Pre-auth WithMiddleware captures 401/404/405 with matched route pattern.
	pm, err := promobs.NewMetrics(promobs.WithGoCollectors(false))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := httpx.New(
		httpx.WithMiddleware(pm.Middleware()),
		httpx.WithAuthVerifier(denyAuth{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/secret/{id}", func(context.Context, httpx.Empty) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.RequireAuth())
	if err := srv.Build(); err != nil {
		t.Fatal(err)
	}
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/secret/99", nil))
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing", nil))
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/secret/99", nil))

	pscrape := httptest.NewRecorder()
	pm.Handler().ServeHTTP(pscrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	pbody := pscrape.Body.String()
	for _, want := range []string{
		`http_requests_total{method="GET",route="/secret/{id}",status="401"} 1`,
		`http_requests_total{method="GET",route="UNMATCHED",status="404"} 1`,
		`http_requests_total{method="POST",route="UNMATCHED",status="405"} 1`,
	} {
		if !strings.Contains(pbody, want) {
			t.Fatalf("pre-auth metrics missing %q\n---\n%s", want, pbody)
		}
	}
}

func TestStatusRecorderFlushAndPostWritePanicPreserves200(t *testing.T) {
	m, err := promobs.NewMetrics(promobs.WithGoCollectors(false))
	if err != nil {
		t.Fatal(err)
	}
	h := m.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("expected statusRecorder to implement http.Flusher")
		}
		w.WriteHeader(http.StatusOK)
		fl.Flush()
		panic("post-write boom")
	}))
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/stream", nil))
	}()
	scrape := httptest.NewRecorder()
	m.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	if !strings.Contains(body, `http_requests_total{method="GET",route="UNMATCHED",status="200"} 1`) {
		t.Fatalf("post-write panic overwrote status 200:\n%s", body)
	}
	if strings.Contains(body, `status="500"`) {
		t.Fatalf("post-write panic recorded bogus 500:\n%s", body)
	}
	if !strings.Contains(body, `http_requests_in_flight 0`) {
		t.Fatalf("in_flight not decremented:\n%s", body)
	}
}
