package resilience_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestOutbound503CountsBreakerAndPreservesFinalResponse(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("upstream down"))
	}))
	defer srv.Close()

	cb, err := resilience.NewCircuitBreaker(
		resilience.WithFailureThreshold(2),
		resilience.WithOpenTimeout(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := resilience.OutboundRoundTripper(http.DefaultTransport,
		resilience.WithOutboundBreaker(cb),
		resilience.WithOutboundRetry(
			resilience.WithMaxAttempts(2),
			resilience.WithBaseDelay(time.Millisecond),
			resilience.WithIdempotent(true),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("final exhausted 503 should return (resp, nil), got err=%v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "upstream down" || resp.Header.Get("Retry-After") != "7" || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unexpected final response: code=%d retry-after=%q body=%q err=%v", resp.StatusCode, resp.Header.Get("Retry-After"), body, err)
	}
	if cb.State() != "open" || hits.Load() != 2 {
		t.Fatalf("expected breaker open after two 503s, state=%s hits=%d", cb.State(), hits.Load())
	}
}

func TestLocalLimiterEvictionScanAndClientIPHardening(t *testing.T) {
	// Shard has maxKeys=2: k1 depleted, k2 full (MRU). New key k3 MUST evict k2 instead of failing closed.
	lim, err := resilience.NewLocalLimiter(
		resilience.WithShards(1),
		resilience.WithMaxKeys(2),
		resilience.WithKeyLimit(0.01, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, _, _ := lim.Allow(ctx, "k1"); !ok {
		t.Fatal("k1 should pass")
	}
	// Trigger k2 lookup with global=0? No, use a second limiter where global rejects k2 before allocation.
	limG, err := resilience.NewLocalLimiter(
		resilience.WithShards(1),
		resilience.WithMaxKeys(1),
		resilience.WithGlobal(0.01, 1),
		resilience.WithKeyLimit(0.01, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := limG.Allow(ctx, "g1"); !ok {
		t.Fatal("g1 should pass")
	}
	if ok, _, _ := limG.Allow(ctx, "g2"); ok {
		t.Fatal("g2 should fail on global without evicting g1")
	}

	// Explicit Finding 6 check: depleted tail (d1) must NOT block d3 when d2 ahead of it is non-depleted.
	limScan, err := resilience.NewLocalLimiter(
		resilience.WithShards(1),
		resilience.WithMaxKeys(2),
		resilience.WithKeyLimit(2, 2),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Deplete d1 completely (0 tokens).
	for range 2 {
		if ok, _, _ := limScan.Allow(ctx, "d1"); !ok {
			t.Fatal("d1 burst should pass")
		}
	}
	// Use only 1 of 2 tokens on d2 (1 token left -> evictable, MRU ahead of depleted d1).
	if ok, _, _ := limScan.Allow(ctx, "d2"); !ok {
		t.Fatal("d2 should pass with 1 token left")
	}
	// Now d1 is depleted at tail, d2 is evictable at head -> d3 MUST succeed by evicting d2.
	if ok, _, _ := limScan.Allow(ctx, "d3"); !ok {
		t.Fatal("d3 should scan past depleted tail d1 and evict non-depleted d2")
	}
	// d1 must still be depleted (NOT evicted!).
	if ok, _, _ := limScan.Allow(ctx, "d1"); ok {
		t.Fatal("d1 should remain depleted and must not have been evicted")
	}

	// Multi-header XFF and malformed hop fail closed.
	_, cidr, _ := net.ParseCIDR("10.0.0.0/8")
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:80"
	r.Header.Add("X-Forwarded-For", "203.0.113.5")
	r.Header.Add("X-Forwarded-For", "10.0.0.2")
	if got := resilience.ClientIP(r, []*net.IPNet{cidr}); got != "203.0.113.5" {
		t.Fatalf("multi-header ClientIP = %q, want 203.0.113.5", got)
	}
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.RemoteAddr = "10.0.0.1:80"
	r2.Header.Set("X-Forwarded-For", "203.0.113.5, not-an-ip, 10.0.0.2")
	if got := resilience.ClientIP(r2, []*net.IPNet{cidr}); got != "10.0.0.1" {
		t.Fatalf("malformed XFF should fail closed to peer, got %q", got)
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRetryReturnsNilWhenContextExpiresDuringWinningCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := resilience.Retry(ctx, func(context.Context, int) error {
		cancel()
		return nil
	}, resilience.WithIdempotent(true), resilience.WithMaxAttempts(2))
	if err != nil {
		t.Fatalf("expected nil when fn succeeded right as ctx canceled, got %v", err)
	}
}

func TestOutboundRoundTripClearsClosedResponseBeforeNextAttemptError(t *testing.T) {
	var hits atomic.Int32
	base := rtFunc(func(r *http.Request) (*http.Response, error) {
		if hits.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("retry me")),
				Header:     make(http.Header),
				Request:    r,
			}, nil
		}
		t.Fatal("unexpected second roundtrip after GetBody failure")
		return nil, nil
	})
	rt, err := resilience.OutboundRoundTripper(base,
		resilience.WithOutboundRetry(
			resilience.WithIdempotent(true),
			resilience.WithMaxAttempts(2),
			resilience.WithBaseDelay(0),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	getBodyErr := errors.New("rewind failed")
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPut, "http://example.com", io.NopCloser(strings.NewReader("payload")))
	req.GetBody = func() (io.ReadCloser, error) { return nil, getBodyErr }

	resp, err := rt.RoundTrip(req)
	if !errors.Is(err, getBodyErr) {
		t.Fatalf("err = %v, want %v", err, getBodyErr)
	}
	if resp != nil {
		t.Fatalf("expected nil resp when retry attempt fails after closing prior 503 body, got %#v", resp)
	}
}

func TestExtraBreakerAndRetryOptions(t *testing.T) {
	var isFailCalled atomic.Int32
	b, err := resilience.NewCircuitBreaker(
		resilience.WithFailureThreshold(1),
		resilience.WithOpenTimeout(5*time.Millisecond),
		resilience.WithProbeLimit(1),
		resilience.WithProbeSuccesses(1),
		resilience.WithIsFailure(func(err error) bool {
			isFailCalled.Add(1)
			return err != nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("boom")
	_ = b.Execute(context.Background(), func(context.Context) error { return sentinel })
	if isFailCalled.Load() == 0 {
		t.Fatal("expected WithIsFailure callback to run")
	}
	var retries int
	err = resilience.Retry(context.Background(), func(_ context.Context, attempt int) error {
		if attempt == 1 {
			return sentinel
		}
		return nil
	},
		resilience.WithIdempotent(true),
		resilience.WithMaxAttempts(2),
		resilience.WithBaseDelay(time.Millisecond),
		resilience.WithIsRetryable(func(e error) bool { return errors.Is(e, sentinel) }),
		resilience.WithOnRetry(func(int, error, time.Duration) { retries++ }),
	)
	if err != nil || retries != 1 {
		t.Fatalf("Retry = (%v, retries=%d), want (nil, 1)", err, retries)
	}
}
