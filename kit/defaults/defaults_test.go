package defaults_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/defaults"
)

type auth struct{}

func (*auth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	if c.Token != "accepted" {
		return contract.Principal{}, errors.New("rejected")
	}
	return contract.Principal{Subject: "bob"}, nil
}

type limiter struct {
	key     string
	allowed bool
	err     error
}

func (l *limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	l.key = key
	return l.allowed, time.Second, l.err
}

func TestEnterpriseSuiteDefaultsFailClosed(t *testing.T) {
	protected := defaults.WithHTTP(func(s *httpx.Server) { s.Raw("GET", "/private", http.NotFoundHandler(), httpx.RequireAuth()) })
	badAdmin, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, opt := range []defaults.Option{nil, protected, defaults.WithServiceName(" "), defaults.WithLogger(nil), defaults.WithAuthenticator((*auth)(nil)), defaults.WithLimiter((*limiter)(nil)), defaults.WithMiddleware(nil), defaults.WithTraceExtractor(nil), defaults.WithAdminTransport(nil), defaults.WithAdminTransport(badAdmin), defaults.WithShutdownTimeout(0), defaults.WithDrainDelay(-1), defaults.WithHTTP(nil), defaults.WithTransports(nil), defaults.WithComponents(nil), defaults.WithAuthenticator(&auth{})} {
		if _, err := defaults.EnterpriseSuite(opt); err == nil {
			t.Fatal("invalid suite accepted")
		}
	}
	for _, opt := range []defaults.Option{defaults.WithAdminTransport(nil), defaults.WithTraceExtractor(nil), defaults.WithLimiter(nil)} {
		if _, err := defaults.EnterpriseSuite(opt); err == nil || strings.Contains(err.Error(), "nil option") {
			t.Fatalf("expected descriptive error, got %v", err)
		}
	}
}

func TestEnterpriseSuiteBindsBeforeRoutes(t *testing.T) {
	var server *httpx.Server
	var log strings.Builder
	lim := new(limiter)
	var meta *spi.CallMeta
	var traceID string
	register := func(s *httpx.Server) {
		server = s
		httpx.Get(s, "/private", func(ctx context.Context, _ httpx.Empty) (httpx.Empty, error) {
			traceID = contract.TraceIDFromContext(ctx)
			return httpx.Empty{}, nil
		}, httpx.RequireAuth())
	}
	suite, err := defaults.EnterpriseSuite(
		defaults.WithHTTP(register),
		defaults.WithLogger(slog.New(slog.NewTextHandler(&log, nil))),
		defaults.WithServiceName("orders"),
		defaults.WithTraceExtractor(func(context.Context) (string, string) { return "trace-A", "span-A" }),
		defaults.WithMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
				meta = m
				return next(ctx, m, v)
			}
		}),
		defaults.WithLimiter(lim), defaults.WithAuthenticator(&auth{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.New(host.WithSuite(suite)); err != nil {
		t.Fatal(err)
	}
	request := func(token string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/private", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "sensitive") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
	}
	request("invalid", 401)
	request("accepted", 429)
	lim.err = errors.New("sensitive")
	request("accepted", 503)
	if meta != nil || lim.key != "bob" {
		t.Fatalf("gate bypass: %v key=%s", meta, lim.key)
	}
	lim.err = nil
	lim.allowed = true
	request("accepted", 204)
	if meta == nil || meta.Principal.Subject != "bob" || traceID != "trace-A" || !strings.Contains(log.String(), "orders") {
		t.Fatalf("meta=%v trace=%s log=%s", meta, traceID, log.String())
	}
}

func TestEnterpriseSuiteReadinessTracksHost(t *testing.T) {
	s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	suite, err := defaults.EnterpriseSuite(defaults.WithTransports(s), defaults.WithReadinessGate(), defaults.WithDrainDelay(0))
	if err != nil {
		t.Fatal(err)
	}
	h, err := host.New(host.WithSuite(suite))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(want int) {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
		if w.Code != want {
			t.Fatalf("ready=%t status=%d", h.Ready(), w.Code)
		}
	}
	probe(503)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	deadline := time.After(2 * time.Second)
	for !h.Ready() {
		select {
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		case <-deadline:
			t.Fatal("not ready")
		case <-time.After(time.Millisecond):
		}
	}
	probe(200)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-deadline:
		t.Fatal("did not drain")
	}
	probe(503)
}

func TestEnterpriseSuitePublicRouteUsesQuota(t *testing.T) {
	l := new(limiter)
	var server *httpx.Server
	_, err := defaults.EnterpriseSuite(defaults.WithLimiter(l), defaults.WithHTTP(func(s *httpx.Server) {
		server = s
		s.Raw("GET", "/public", http.NotFoundHandler(), httpx.Public())
	}))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	server.ServeHTTP(w, httptest.NewRequest("GET", "/public", nil))
	if w.Code != 429 || l.key == "" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("public route quota/Retry-After: status=%d key=%q retry=%q", w.Code, l.key, w.Header().Get("Retry-After"))
	}
}

func TestEnterpriseSuiteReadyzBypassesLimiterAndPreservesHTTPOpts(t *testing.T) {
	l := new(limiter)
	var server *httpx.Server
	var userLog strings.Builder
	_, err := defaults.EnterpriseSuite(
		defaults.WithLimiter(l),
		defaults.WithReadinessGate(),
		defaults.WithDrainDelay(0),
		defaults.WithHTTP(func(s *httpx.Server) {
			server = s
			s.Raw("GET", "/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(150 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
			}), httpx.Public())
		}, httpx.WithAddr("127.0.0.1:0"), httpx.WithLogger(slog.New(slog.NewTextHandler(&userLog, nil))), httpx.WithWriteTimeout(-1)),
	)
	if err == nil {
		// Re-run with positive timeout; above checks user httpx opt isn't swallowed before validation.
		t.Fatal("expected invalid user WriteTimeout error")
	}
	suite, err := defaults.EnterpriseSuite(
		defaults.WithLimiter(l),
		defaults.WithReadinessGate(),
		defaults.WithDrainDelay(0),
		defaults.WithHTTP(func(s *httpx.Server) {
			server = s
			s.Raw("GET", "/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), httpx.Public())
		}, httpx.WithWriteTimeout(2*time.Minute)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.New(host.WithSuite(suite)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	server.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
	// Host is not running yet so /readyz returns 503 (NOT 429 from limiter!).
	if w.Code != http.StatusServiceUnavailable || l.key != "" {
		t.Fatalf("/readyz hit limiter: status=%d key=%q", w.Code, l.key)
	}
}
