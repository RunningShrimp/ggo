package resilience_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

func TestLocalLimiterRejectsNaNAndNoCrossBucketBurn(t *testing.T) {
	if _, err := resilience.NewLocalLimiter(resilience.WithGlobal(math.NaN(), 1)); err == nil {
		t.Fatal("expected NaN rate to fail")
	}
	if _, err := resilience.NewLocalLimiter(resilience.WithKeyLimit(math.Inf(1), 1)); err == nil {
		t.Fatal("expected Inf rate to fail")
	}

	// Key burst=1, global burst=1: k1 succeeds, k2 burns? NO — k2 fails on global
	// and MUST NOT burn k2's own key token!
	lim, err := resilience.NewLocalLimiter(
		resilience.WithGlobal(1, 1),
		resilience.WithKeyLimit(0.01, 1),
	)
	if err != nil {
		t.Fatalf("NewLocalLimiter failed: %v", err)
	}
	var _ spi.Limiter = lim

	ctx := context.Background()
	if ok, _, err := lim.Allow(ctx, "k1"); err != nil || !ok {
		t.Fatalf("k1 first allow failed: ok=%v err=%v", ok, err)
	}
	// Global is now empty; k2 must be rejected without burning k2's token.
	if ok, retry, _ := lim.Allow(ctx, "k2"); ok || retry <= 0 {
		t.Fatalf("k2 should be rejected by global: ok=%v retry=%v", ok, retry)
	}
	// Wait for global to refill (1s at 1/s); k2 still has its unburned token, k1 does not.
	time.Sleep(1050 * time.Millisecond)
	if ok, _, _ := lim.Allow(ctx, "k1"); ok {
		t.Fatal("k1 should still be rejected by key bucket (not refilled yet)")
	}
	// k1 rejection above MUST NOT have burned the refilled global token!
	if ok, _, _ := lim.Allow(ctx, "k2"); !ok {
		t.Fatal("k2 should succeed: neither global rejection nor k1 rejection should burn its/global token")
	}
}

func TestRateLimitAndMaxInFlightJSON429(t *testing.T) {
	lim, err := resilience.NewLocalLimiter(resilience.WithGlobal(0.1, 1))
	if err != nil {
		t.Fatal(err)
	}
	mw, err := resilience.RateLimit(lim, func(*http.Request) (string, bool) { return "u1", true })
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, httptest.NewRequest("GET", "/", nil))
	if w1.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", w1.Code)
	}
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, httptest.NewRequest("GET", "/", nil))
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", w2.Code)
	}
	if w2.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(w2.Body).Decode(&body); err != nil || body.Error.Code != "RATE_LIMITED" {
		t.Fatalf("unexpected 429 JSON: %+v err=%v", body, err)
	}

	maxMW, err := resilience.MaxInFlight(1, 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	mh := maxMW(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	go mh.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	<-started
	wm := httptest.NewRecorder()
	mh.ServeHTTP(wm, httptest.NewRequest("GET", "/", nil))
	close(release)
	if wm.Code != http.StatusTooManyRequests || wm.Header().Get("Retry-After") != "2" {
		t.Fatalf("MaxInFlight status=%d Retry-After=%q, want 429/2", wm.Code, wm.Header().Get("Retry-After"))
	}
}

func TestClientIPTrustedProxies(t *testing.T) {
	_, cidr, _ := net.ParseCIDR("10.0.0.0/8")
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.1.2.3:12345"
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 10.2.3.4")
	if got := resilience.ClientIP(r, []*net.IPNet{cidr}); got != "203.0.113.9" {
		t.Fatalf("ClientIP trusted = %q, want 203.0.113.9", got)
	}
	r.RemoteAddr = "198.51.100.7:12345"
	if got := resilience.ClientIP(r, []*net.IPNet{cidr}); got != "198.51.100.7" {
		t.Fatalf("ClientIP untrusted = %q, want 198.51.100.7", got)
	}
}

func TestCircuitBreakerRollingWindowAndStateChange(t *testing.T) {
	var transitions []string
	cb, err := resilience.NewCircuitBreaker(
		resilience.WithBreakerName("downstream"),
		resilience.WithFailureThreshold(10),
		resilience.WithWindowSize(4),
		resilience.WithMinRequests(4),
		resilience.WithFailureRate(0.5),
		resilience.WithOpenTimeout(50*time.Millisecond),
		resilience.WithProbeLimit(1),
		resilience.WithOnStateChange(func(_, from, to string) {
			transitions = append(transitions, from+"->"+to)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	boom := errors.New("boom")
	_ = cb.Execute(ctx, func(context.Context) error { return nil })
	_ = cb.Execute(ctx, func(context.Context) error { return boom })
	_ = cb.Execute(ctx, func(context.Context) error { return nil })
	_ = cb.Execute(ctx, func(context.Context) error { return boom })
	if cb.State() != "open" {
		t.Fatalf("state = %q, want open after 50%% failure rate", cb.State())
	}
	if len(transitions) != 1 || transitions[0] != "closed->open" {
		t.Fatalf("transitions = %v", transitions)
	}
}

func TestRetryRejectsNegativeDelayAndOutboundDeadlineBudget(t *testing.T) {
	if err := resilience.Retry(context.Background(), func(context.Context, int) error { return nil },
		resilience.WithIdempotent(true),
		resilience.WithBaseDelay(-time.Millisecond),
	); err == nil {
		t.Fatal("expected negative delay error")
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rt, err := resilience.OutboundRoundTripper(http.DefaultTransport,
		resilience.WithMinRemainingBudget(200*time.Millisecond),
		resilience.WithOutboundRetry(
			resilience.WithMaxAttempts(2),
			resilience.WithBaseDelay(5*time.Millisecond),
			resilience.WithIdempotent(true),
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Insufficient budget fails fast before hitting upstream.
	shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(shortCtx, http.MethodGet, srv.URL, nil)
	if _, err := rt.RoundTrip(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded for low budget, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 hits on low budget, got %d", hits.Load())
	}

	// Sufficient budget retries idempotent GET once and succeeds.
	okCtx, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(okCtx, http.MethodGet, srv.URL, nil)
	resp, err := rt.RoundTrip(req2)
	if err != nil {
		t.Fatalf("expected retry success, got %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("status=%d hits=%d, want 200/2", resp.StatusCode, hits.Load())
	}
}
