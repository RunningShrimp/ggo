package resilience

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestMaxInFlight(t *testing.T) {
	mw, err := MaxInFlight(2, time.Second)
	if err != nil {
		t.Fatalf("MaxInFlight: %v", err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	srv := mw(handler)

	// 并发 5 个请求，仅 2 个放行，3 个 429。
	var wg sync.WaitGroup
	var ok429, ok200 int32
	var mu sync.Mutex
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
			mu.Lock()
			defer mu.Unlock()
			if rec.Code == http.StatusTooManyRequests {
				if rec.Header().Get("Retry-After") != "1" {
					t.Errorf("Retry-After = %q, want 1", rec.Header().Get("Retry-After"))
				}
				ok429++
			} else if rec.Code == http.StatusOK {
				ok200++
			}
		}()
	}
	wg.Wait()
	if ok200 != 2 || ok429 != 3 {
		t.Fatalf("got 200=%d 429=%d, want 2/3", ok200, ok429)
	}

	if _, err := MaxInFlight(0, time.Second); err == nil {
		t.Fatal("limit=0 should fail construction")
	}
}

func TestRateLimitGlobalAndKey(t *testing.T) {
	// 全局桶：Burst=2，Rate 极低 ⇒ 第三发立即 429。
	mw, err := RateLimit(RateLimitConfig{
		Global:     &BucketSpec{Rate: 0.001, Burst: 2},
		RetryAfter: 3 * time.Second,
	})
	if err != nil {
		t.Fatalf("RateLimit: %v", err)
	}
	srv := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a", nil))
		if rec.Code != 200 {
			t.Fatalf("req %d: got %d, want 200", i, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a", nil))
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "3" {
		t.Fatalf("third req: %d Retry-After=%q, want 429/3", rec.Code, rec.Header().Get("Retry-After"))
	}

	// 按 Key 限流：不同 Key 互不影响；LRU 有界（黑盒验证）。
	// MaxKeys=2：连打 3 个 Key 后最旧桶 a 被逐出 ⇒ a 再次命中拿到新桶（放行）。
	keyMW, err := RateLimit(RateLimitConfig{
		KeyFunc:  func(r *http.Request) (string, bool) { return r.Header.Get("X-Key"), true },
		KeyLimit: BucketSpec{Rate: 0.001, Burst: 1},
		MaxKeys:  2,
	})
	if err != nil {
		t.Fatalf("RateLimit key: %v", err)
	}
	keySrv := keyMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	hit := func(k string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/a", nil)
		req.Header.Set("X-Key", k)
		keySrv.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, k := range []string{"a", "b", "c"} {
		if code := hit(k); code != 200 {
			t.Fatalf("key %s first hit: %d, want 200", k, code)
		}
	}
	// a 的桶已被逐出 ⇒ 新桶放行；若未逐出则应为 429。
	if code := hit("a"); code != 200 {
		t.Fatalf("evicted key a re-hit: %d, want 200 (fresh bucket)", code)
	}
	// c 未被逐出（LRU 前端）且桶已空 ⇒ 429。
	if code := hit("c"); code != 429 {
		t.Fatalf("live key c re-hit: %d, want 429", code)
	}

	if _, err := RateLimit(RateLimitConfig{}); err == nil {
		t.Fatal("no global and no keyfunc should fail")
	}
}

func TestCircuitBreakerTransitions(t *testing.T) {
	cb, err := NewCircuitBreaker(
		WithName("downstream"),
		WithFailureThreshold(2),
		WithOpenTimeout(30*time.Millisecond),
		WithProbeLimit(1),
		WithProbeSuccesses(2),
	)
	if err != nil {
		t.Fatalf("NewCircuitBreaker: %v", err)
	}

	boom := errors.New("boom")
	// Closed：连续 2 次失败 → Open。
	if err := cb.Execute(func() error { return boom }); err == nil {
		t.Fatal("want failure")
	}
	if err := cb.Execute(func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("second failure err = %v", err)
	}
	if st := cb.State(); st != "open" {
		t.Fatalf("state = %s, want open", st)
	}
	// Open：快速失败。
	if err := cb.Execute(func() error { return nil }); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("open-state err = %v, want ErrCircuitOpen", err)
	}

	// 冷却到期 → Half-Open；探测成功 1 次还不够（ProbeSuccesses=2）。
	time.Sleep(35 * time.Millisecond)
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("half-open probe 1: %v", err)
	}
	if st := cb.State(); st != "half_open" {
		t.Fatalf("state = %s, want half_open", st)
	}
	// 探测成功 2 次 → Closed。
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("half-open probe 2: %v", err)
	}
	if st := cb.State(); st != "closed" {
		t.Fatalf("state = %s, want closed", st)
	}

	// Half-Open 探测失败 → 立即回 Open（重新冷却）。
	// 先重新击穿：连续 2 次失败 → Open；冷却后首个成功探测仍 half_open
	// （probeOK=1 < ProbeSuccesses=2）；随后失败探测 → 回 Open。
	if err := cb.Execute(func() error { return boom }); err == nil {
		t.Fatal("want failure")
	}
	if err := cb.Execute(func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("second failure err = %v", err)
	}
	if st := cb.State(); st != "open" {
		t.Fatalf("state = %s, want open (re-tripped)", st)
	}
	time.Sleep(35 * time.Millisecond)
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("half-open probe 1 (round 2): %v", err)
	}
	if st := cb.State(); st != "half_open" {
		t.Fatalf("state = %s, want half_open", st)
	}
	if err := cb.Execute(func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("half-open failing probe err = %v", err)
	}
	if st := cb.State(); st != "open" {
		t.Fatalf("after failing probe state = %s, want open", st)
	}

	if _, err := NewCircuitBreaker(WithFailureThreshold(0), WithOpenTimeout(time.Second), WithProbeLimit(1)); err == nil {
		t.Fatal("threshold=0 should fail construction")
	}
}

func TestCircuitBreakerConcurrentProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cb *CircuitBreaker
		cb, err := NewCircuitBreaker(WithFailureThreshold(1), WithOpenTimeout(time.Second), WithProbeLimit(2),
			WithIsFailure(func(error) bool {
				// 用户回调可以查询状态，不应持锁运行。
				return cb.State() != "open"
			}))
		if err != nil {
			t.Fatal(err)
		}
		boom := errors.New("downstream")
		cb.Execute(func() error { return boom })
		time.Sleep(time.Second)

		release := make(chan struct{})
		go cb.Execute(func() error { <-release; return nil })
		synctest.Wait()
		cb.Execute(func() error {
			time.Sleep(2 * time.Second)
			return boom
		})
		if err := cb.Execute(func() error { return boom }); !errors.Is(err, ErrCircuitOpen) {
			t.Errorf("cooldown must start at failure, got %v", err)
		}
		close(release)
		synctest.Wait()
		if st := cb.State(); st != "open" {
			t.Fatalf("late success changed state to %s", st)
		}
		time.Sleep(time.Second)
		if err := cb.Execute(func() error { return nil }); err != nil || cb.State() != "closed" {
			t.Fatalf("probe after cooldown: err=%v state=%s", err, cb.State())
		}
	})
}

func TestCircuitBreakerProbePanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cb, err := NewCircuitBreaker(WithFailureThreshold(1), WithOpenTimeout(time.Second), WithProbeLimit(1))
		if err != nil {
			t.Fatal(err)
		}
		boom := errors.New("downstream")
		cb.Execute(func() error { return boom })
		time.Sleep(time.Second)
		func() {
			defer func() {
				if recover() != boom {
					t.Fatal("probe did not propagate the original panic")
				}
			}()
			cb.Execute(func() error { panic(boom) })
		}()
		if cb.State() != "open" {
			t.Fatalf("state after panic = %s", cb.State())
		}
		time.Sleep(time.Second)
		if err := cb.Execute(func() error { return nil }); err != nil {
			t.Fatalf("probe slot was not released: %v", err)
		}
	})
}

func TestRetryBackoffAndCancellation(t *testing.T) {
	// 可重试错误：第 3 次成功。
	attempts := 0
	err := Retry(context.Background(), RetryConfig{
		MaxAttempts: 3,
		BaseDelay:   time.Millisecond,
		MaxDelay:    5 * time.Millisecond,
		Idempotent:  true,
	}, func(ctx context.Context, attempt int) error {
		attempts++
		if attempts < 3 {
			return errors.New("transient")
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("err=%v attempts=%d, want nil/3", err, attempts)
	}

	// 不可重试错误立即上抛，不再尝试。
	attempts = 0
	err = Retry(context.Background(), RetryConfig{
		MaxAttempts: 5,
		BaseDelay:   time.Millisecond,
		Idempotent:  true,
		IsRetryable: func(err error) bool { return false },
	}, func(ctx context.Context, attempt int) error {
		attempts++
		return errors.New("permanent")
	})
	if attempts != 1 || err == nil {
		t.Fatalf("non-retryable: attempts=%d err=%v, want 1/non-nil", attempts, err)
	}

	// 调用前已取消，连首次尝试也应跳过。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = Retry(ctx, RetryConfig{
		MaxAttempts: 3,
		BaseDelay:   time.Hour,
		Idempotent:  true,
	}, func(context.Context, int) error {
		t.Fatal("executed a cancelled attempt")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled retry err = %v, want context.Canceled", err)
	}

	// 未声明幂等 ⇒ 构造期拒绝。
	if err := Retry(context.Background(), RetryConfig{MaxAttempts: 2},
		func(ctx context.Context, attempt int) error { return nil }); err == nil {
		t.Fatal("non-idempotent retry should be rejected")
	}
}

func TestRetryDelaySaturates(t *testing.T) {
	cfg := RetryConfig{MaxAttempts: 65, BaseDelay: time.Nanosecond, MaxDelay: time.Nanosecond, Idempotent: true}
	boom := errors.New("downstream")
	calls := 0
	err := Retry(t.Context(), cfg, func(context.Context, int) error {
		calls++
		return boom
	})
	if !errors.Is(err, boom) || calls != cfg.MaxAttempts {
		t.Fatalf("retry err=%v attempts=%d", err, calls)
	}
}

func TestRateLimitKeyBeforeGlobalAndNaN(t *testing.T) {
	// NaN / +Inf / -Inf rates must fail construction.
	for _, badRate := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -1} {
		if _, err := RateLimit(RateLimitConfig{
			Global: &BucketSpec{Rate: badRate, Burst: 1},
		}); err == nil {
			t.Fatalf("global rate %v should fail construction", badRate)
		}
		if _, err := RateLimit(RateLimitConfig{
			KeyFunc:  func(*http.Request) (string, bool) { return "k", true },
			KeyLimit: BucketSpec{Rate: badRate, Burst: 1},
		}); err == nil {
			t.Fatalf("key rate %v should fail construction", badRate)
		}
	}

	// Single abusive key exhausting its own bucket must NOT drain global bucket.
	mw, err := RateLimit(RateLimitConfig{
		Global:     &BucketSpec{Rate: 0.001, Burst: 2},
		KeyFunc:    func(r *http.Request) (string, bool) { return r.Header.Get("X-Key"), true },
		KeyLimit:   BucketSpec{Rate: 0.001, Burst: 1},
		RetryAfter: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("RateLimit: %v", err)
	}
	srv := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	hit := func(k string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("X-Key", k)
		srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := hit("bad"); rec.Code != http.StatusOK {
		t.Fatalf("bad #1: got %d, want 200", rec.Code)
	}
	// bad #2..#4 rejected by per-key limit; must return JSON 429 and Retry-After: 1.
	for i := 2; i <= 4; i++ {
		rec := hit("bad")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("bad #%d: got %d, want 429", i, rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("bad #%d Retry-After = %q, want 1", i, got)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("bad #%d Content-Type = %q, want application/json", i, ct)
		}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("bad #%d body not JSON (%q): %v", i, rec.Body.String(), err)
		}
		if body.Error.Code != "RATE_LIMITED" {
			t.Fatalf("bad #%d error.code = %q, want RATE_LIMITED", i, body.Error.Code)
		}
	}
	// good key must still get the remaining global token!
	if rec := hit("good"); rec.Code != http.StatusOK {
		t.Fatalf("good #1: got %d, want 200 (global bucket must not be drained by abusive key)", rec.Code)
	}
	// Now global bucket is drained (2/2 consumed).
	if rec := hit("good2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("good2 #1: got %d, want 429 (global exhausted)", rec.Code)
	}

	// MaxInFlight 0.2s Retry-After rounds up to 1 and returns JSON 429.
	mif, err := MaxInFlight(1, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("MaxInFlight: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	mifSrv := mif(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		mifSrv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	<-entered
	rec := httptest.NewRecorder()
	mifSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	close(release)
	<-done
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("MaxInFlight 2nd req = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("MaxInFlight Retry-After = %q, want 1", got)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("MaxInFlight Content-Type = %q, want application/json", ct)
	}
}
