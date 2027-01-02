package otelobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var (
	_ host.Component = (*otelobs.Provider)(nil)
	_ host.Starter   = (*otelobs.Provider)(nil)
	_ host.Stopper   = (*otelobs.Provider)(nil)
)

func TestNewProvider_OptionValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := otelobs.NewProvider(ctx, nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := otelobs.NewProvider(ctx, otelobs.WithServiceName("")); err == nil {
		t.Fatal("expected error for empty service name")
	}
	if _, err := otelobs.NewProvider(ctx, otelobs.WithShutdownTimeout(0)); err == nil {
		t.Fatal("expected error for zero shutdown timeout")
	}
	if _, err := otelobs.NewProvider(ctx, otelobs.WithName("")); err == nil {
		t.Fatal("expected error for empty component name")
	}
}

func TestProvider_W3CPropagationAndTraceExtractor(t *testing.T) {
	origGlobal := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(
		context.Background(),
		otelobs.WithServiceName("order-svc"),
		otelobs.WithServiceVersion("1.0.0"),
		otelobs.WithSpanProcessor(rec),
	)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if err := p.OnStart(context.Background()); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	t.Cleanup(func() { _ = p.OnStop(context.Background()) })

	if otel.GetTracerProvider() != origGlobal {
		t.Fatal("NewProvider must not mutate global otel TracerProvider")
	}

	ext := p.TraceExtractor()
	if tid, sid := ext(context.Background()); tid != "" || sid != "" {
		t.Fatalf("expected empty ids outside span, got %q %q", tid, sid)
	}

	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingSpanID = "00f067aa0ba902b7"
	incomingTP := "00-" + incomingTraceID + "-" + incomingSpanID + "-01"
	incomingTS := "vendor=foo"

	var gotOutTP, gotOutTS string
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOutTP = r.Header.Get("Traceparent")
		gotOutTS = r.Header.Get("Tracestate")
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	var insideTID, insideSID string
	srv, err := httpx.New(
		httpx.WithTraceExtractor(ext),
		httpx.WithMiddleware(p.Middleware()),
	)
	if err != nil {
		t.Fatal(err)
	}
	rt := p.WrapRoundTripper(http.DefaultTransport)
	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}

	httpx.Get(srv, "/orders/{id}", func(ctx context.Context, _ httpx.Empty) (map[string]string, error) {
		insideTID, insideSID = ext(ctx)
		outReq, rerr := http.NewRequestWithContext(ctx, http.MethodGet, downstream.URL+"/pay", nil)
		if rerr != nil {
			return nil, rerr
		}
		resp, cerr := client.Do(outReq)
		if cerr != nil {
			return nil, cerr
		}
		_ = resp.Body.Close()
		if outReq.Header.Get("Traceparent") != "" {
			t.Error("WrapRoundTripper must not mutate caller request headers")
		}
		return map[string]string{"trace_id": insideTID}, nil
	}, httpx.Public())

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/orders/42", nil)
	req.Header.Set("Traceparent", incomingTP)
	req.Header.Set("Tracestate", incomingTS)
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if insideTID != incomingTraceID || len(insideSID) != 16 || insideSID == incomingSpanID {
		t.Fatalf("unexpected extracted trace/span: tid=%q sid=%q", insideTID, insideSID)
	}
	if !strings.Contains(gotOutTP, incomingTraceID) || gotOutTS != incomingTS {
		t.Fatalf("outbound W3C propagation mismatch: tp=%q ts=%q", gotOutTP, gotOutTS)
	}

	spans := rec.Ended()
	if len(spans) < 2 {
		t.Fatalf("expected >= 2 spans (client+server), got %d", len(spans))
	}
	var sawRoute bool
	for _, s := range spans {
		if s.SpanContext().TraceID().String() != incomingTraceID {
			t.Fatalf("span %s trace_id mismatch: %s", s.Name(), s.SpanContext().TraceID())
		}
		for _, a := range s.Attributes() {
			if string(a.Key) == "http.route" && a.Value.AsString() == "/orders/{id}" {
				sawRoute = true
			}
		}
	}
	if !sawRoute {
		t.Fatal("expected server span to record http.route=/orders/{id}")
	}
}

func TestProvider_ErrorStatusAnd5xx(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(context.Background(), otelobs.WithSpanProcessor(rec))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.OnStop(context.Background()) })

	h := p.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))

	spans := rec.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Fatalf("expected 1 error span, got %+v", spans)
	}
}

type blockingExporter struct {
	exported atomic.Int64
	block    time.Duration
}

func (b *blockingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if b.block > 0 {
		select {
		case <-time.After(b.block):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b.exported.Add(int64(len(spans)))
	return nil
}

func (b *blockingExporter) Shutdown(context.Context) error { return nil }

func TestProvider_OnStopFlushesAndBoundsTimeout(t *testing.T) {
	exp := &blockingExporter{}
	p, err := otelobs.NewProvider(
		context.Background(),
		otelobs.WithExporter(exp),
		otelobs.WithShutdownTimeout(2*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	h := p.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ping", nil))

	if err := p.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop flush failed: %v", err)
	}
	if exp.exported.Load() != 1 {
		t.Fatalf("expected 1 flushed span on OnStop, got %d", exp.exported.Load())
	}
	// Idempotent second stop.
	if err := p.OnStop(context.Background()); err != nil {
		t.Fatalf("second OnStop failed: %v", err)
	}

	// Bounded timeout when exporter hangs.
	slow := &blockingExporter{block: 5 * time.Second}
	p2, err := otelobs.NewProvider(
		context.Background(),
		otelobs.WithExporter(slow),
		otelobs.WithShutdownTimeout(80*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	h2 := p2.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	h2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/slow", nil))

	start := time.Now()
	_ = p2.OnStop(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("OnStop did not bound shutdown timeout: took %v", elapsed)
	}
}

func TestExtraResourceAndSamplerOptions(t *testing.T) {
	p, err := otelobs.NewProvider(
		context.Background(),
		otelobs.WithResource(resource.Empty()),
		otelobs.WithSampler(sdktrace.NeverSample()),
	)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	defer func() { _ = p.OnStop(context.Background()) }()
}

func TestTraceIDPopulatedOnRootSpanLogAndError(t *testing.T) {
	for _, mode := range []string{"error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			p, err := otelobs.NewProvider(t.Context(), otelobs.WithSpanProcessor(rec))
			if err != nil {
				t.Fatal(err)
			}
			defer p.OnStop(t.Context())
			var logs bytes.Buffer
			s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), httpx.WithMiddleware(p.Middleware()), httpx.WithTraceExtractor(p.TraceExtractor()))
			if err != nil {
				t.Fatal(err)
			}
			var inside string
			httpx.Get(s, "/fail", func(ctx context.Context, _ httpx.Empty) (httpx.Empty, error) {
				inside = contract.TraceIDFromContext(ctx)
				if mode == "panic" {
					panic("oops")
				}
				return httpx.Empty{}, contract.NewError(contract.KindInternal, "", "failed")
			}, httpx.Public())
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("GET", "/fail", nil))
			spans := rec.Ended()
			if w.Code != 500 || len(spans) != 1 || !spans[0].SpanContext().IsValid() {
				t.Fatalf("status %d, spans %v", w.Code, spans)
			}
			want := spans[0].SpanContext().TraceID().String()
			var body struct {
				Error struct {
					ID string `json:"trace_id"`
				} `json:"error"`
			}
			if err = json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			var access string
			dec := json.NewDecoder(&logs)
			for dec.More() {
				var entry struct {
					Msg string
					ID  string `json:"trace_id"`
				}
				if err = dec.Decode(&entry); err != nil {
					t.Fatal(err)
				}
				if entry.Msg == "request" {
					access = entry.ID
				}
			}
			if inside != want || access != want || body.Error.ID != want {
				t.Fatalf("span=%q handler=%q access=%q JSON=%q", want, inside, access, body.Error.ID)
			}
		})
	}
}

type failingRT struct{ err error }

func (f failingRT) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestWrapRoundTripperSanitizesURLError(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithSpanProcessor(rec))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.OnStop(t.Context()) })
	rawErr := &url.Error{Op: "Get", URL: "https://alice:secretpass@api.example.com/pay?api_key=tok123", Err: context.DeadlineExceeded}
	rt := p.WrapRoundTripper(failingRT{err: rawErr})
	req := httptest.NewRequest(http.MethodGet, "https://alice:secretpass@api.example.com/pay?api_key=tok123", nil)
	resp, got := rt.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(got, rawErr) {
		t.Fatalf("expected original error returned to caller, got %v", got)
	}
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	desc := spans[0].Status().Description
	if strings.Contains(desc, "secretpass") || strings.Contains(desc, "tok123") {
		t.Fatalf("span status leaked URL credentials/query: %q", desc)
	}
	for _, ev := range spans[0].Events() {
		for _, a := range ev.Attributes {
			if strings.Contains(a.Value.AsString(), "secretpass") || strings.Contains(a.Value.AsString(), "tok123") {
				t.Fatalf("span event leaked URL credentials/query: %s=%s", a.Key, a.Value.AsString())
			}
		}
	}
}

func TestBaggageMethodNormalizationAndPanicSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithSpanProcessor(rec))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.OnStop(t.Context()) })

	var gotBaggage string
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBaggage = r.Header.Get("Baggage")
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	// Default WrapRoundTripper MUST NOT leak ingress Baggage downstream.
	client := &http.Client{Transport: p.WrapRoundTripper(http.DefaultTransport)}
	h := p.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), "BREW", downstream.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("BREW", "/teapot", nil)
	req.Header.Set("Baggage", "tenant=acme")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if gotBaggage != "" {
		t.Fatalf("default WrapRoundTripper leaked Baggage downstream: %q", gotBaggage)
	}

	// Opt-in WithBaggagePropagation(true) propagates Baggage.
	pBag, err := otelobs.NewProvider(t.Context(), otelobs.WithBaggagePropagation(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pBag.OnStop(t.Context()) })
	bagClient := &http.Client{Transport: pBag.WrapRoundTripper(http.DefaultTransport)}
	pBag.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, downstream.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := bagClient.Do(outReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(httptest.NewRecorder(), req)
	if gotBaggage != "tenant=acme" {
		t.Fatalf("expected Baggage propagated with opt-in, got %q", gotBaggage)
	}

	// Unrecovered panic must still record codes.Error and HTTP 500 on span before End().
	panicHandler := p.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	func() {
		defer func() { _ = recover() }()
		panicHandler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()

	spans := rec.Ended()
	if len(spans) != 3 {
		t.Fatalf("expected 3 spans (client, server, panic), got %d", len(spans))
	}
	for _, s := range spans[:2] {
		if s.Name() != "OTHER" {
			t.Fatalf("expected non-standard method normalized to OTHER, got %q", s.Name())
		}
		for _, a := range s.Attributes() {
			if string(a.Key) == "http.request.method" && a.Value.AsString() != "OTHER" {
				t.Fatalf("expected http.request.method=OTHER, got %q", a.Value.AsString())
			}
		}
	}
	panicSpan := spans[2]
	if panicSpan.Status().Code != codes.Error {
		t.Fatalf("expected panic span status Error, got %v", panicSpan.Status().Code)
	}
	var statusCode int64
	for _, a := range panicSpan.Attributes() {
		if string(a.Key) == "http.response.status_code" {
			statusCode = a.Value.AsInt64()
		}
	}
	if statusCode != http.StatusInternalServerError {
		t.Fatalf("expected panic span http.response.status_code=500, got %d", statusCode)
	}
}

func TestStatusRecorderFlushAndPostWritePanicPreserves200(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithSpanProcessor(rec))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.OnStop(t.Context()) })

	h := p.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Fatalf("expected panic span status Error, got %v", spans[0].Status().Code)
	}
	var statusCode int64
	for _, a := range spans[0].Attributes() {
		if string(a.Key) == "http.response.status_code" {
			statusCode = a.Value.AsInt64()
		}
	}
	if statusCode != http.StatusOK {
		t.Fatalf("post-write panic overwrote status: got %d, want 200", statusCode)
	}
}
