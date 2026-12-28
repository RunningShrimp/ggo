package resilience_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	r "github.com/RunningShrimp/ggo/kit/resilience"
)

type cache struct {
	mu   sync.Mutex
	rows map[[2]string]spi.IdempotencyRecord
	fail bool
}

func (c *cache) Begin(ctx context.Context, s, k, h string, d time.Duration) (*spi.IdempotencyRecord, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail {
		return nil, false, errors.New("offline")
	}
	if c.rows == nil {
		c.rows = make(map[[2]string]spi.IdempotencyRecord)
	}
	id := [2]string{s, k}
	now := time.Now()
	if row, ok := c.rows[id]; ok && (row.InFlight && row.LeaseUntil.After(now) || row.ExpiresAt.After(now)) {
		if row.RequestHash != h {
			return nil, false, spi.ErrIdempotencyConflict
		}
		if row.InFlight {
			return nil, false, spi.ErrIdempotencyInFlight
		}
		return &row, false, nil
	}
	c.rows[id] = spi.IdempotencyRecord{InFlight: true, LeaseUntil: now.Add(d), RequestHash: h}
	return nil, true, nil
}
func (c *cache) Complete(ctx context.Context, s, k string, row spi.IdempotencyRecord, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	row.ExpiresAt = time.Now().Add(d)
	c.rows[[2]string{s, k}] = row
	return nil
}
func (c *cache) Release(ctx context.Context, s, k string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	delete(c.rows, [2]string{s, k})
	return nil
}
func wrap(t *testing.T, c *cache, f http.HandlerFunc, opts ...r.IdempotencyOption) http.Handler {
	t.Helper()
	mw, err := r.IdempotencyHTTPMiddleware(append(opts, r.WithIdempotencyStore(c))...)
	if err != nil {
		t.Fatal(err)
	}
	return mw(f)
}
func attempt(h http.Handler, body string, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/orders", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "once")
	for _, opt := range opts {
		opt(req)
	}
	h.ServeHTTP(w, req)
	return w
}
func TestIdempotencyMiddleware_ConcurrentDuplicateExecutesOnce(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	h := wrap(t, &cache{}, func(w http.ResponseWriter, req *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "private")
		w.WriteHeader(201)
		_, _ = io.Copy(w, req.Body)
	})
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- attempt(h, "ok") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler not reached")
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			w := attempt(h, "ok")
			if w.Code != 409 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "IDEMPOTENCY_IN_PROGRESS") {
				t.Errorf("in flight %v", w)
			}
		})
	}
	wg.Wait()
	close(release)
	if w := <-first; w.Code != 201 || w.Body.String() != "ok" || w.Header().Get("Set-Cookie") != "private" {
		t.Fatal(w)
	}
	w := attempt(h, "ok")
	if w.Code != 201 || w.Body.String() != "ok" || w.Header().Get("Idempotency-Replayed") != "true" || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Content-Type") != "application/json" || calls.Load() != 1 {
		t.Fatalf("replay %+v calls=%d", w, calls.Load())
	}
}
func TestIdempotencyMiddleware_PayloadMismatchReturns409(t *testing.T) {
	calls := 0
	h := wrap(t, &cache{}, func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(204) }, r.WithIdempotencyMaxBodyBytes(4))
	if w := attempt(h, "x"); w.Code != 204 {
		t.Fatal(w)
	}
	for _, modify := range []func(*http.Request){func(req *http.Request) { req.Method = "PUT" }, func(req *http.Request) { req.URL.Path = "/other" }, func(req *http.Request) { req.Header.Set("Content-Type", "text/plain") }} {
		if w := attempt(h, "x", modify); w.Code != 409 || !strings.Contains(w.Body.String(), "IDEMPOTENCY_CONFLICT") {
			t.Fatal(w)
		}
	}
	if w := attempt(h, "y"); w.Code != 409 {
		t.Fatal(w)
	}
	if w := attempt(h, "12345"); w.Code != 413 {
		t.Fatal(w)
	}
	for _, k := range []string{"", "x y", "a\nb", strings.Repeat("a", 129), "☃"} {
		if w := attempt(h, "x", func(q *http.Request) { q.Header.Set("Idempotency-Key", k) }); w.Code != 400 {
			t.Fatal(w)
		}
	}
	for _, p := range []contract.Principal{{Subject: "a", Tenant: "b"}, {Subject: "a", Tenant: "c"}, {Subject: "b", Tenant: "b"}} {
		if w := attempt(h, "y", func(q *http.Request) { *q = *q.WithContext(contract.ContextWithPrincipal(q.Context(), p)) }); w.Code != 204 {
			t.Fatal(w)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
}
func TestIdempotencyMiddleware_StreamsBypass(t *testing.T) {
	h := wrap(t, &cache{fail: true}, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) })
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		if w := attempt(h, "", func(q *http.Request) { q.Method = method }); w.Code != 202 {
			t.Fatal(w)
		}
	}
	for k, v := range map[string]string{"Accept": "text/event-stream, */*", "Content-Type": "text/event-stream; charset=utf-8", "Upgrade": "websocket", "Transfer-Encoding": "chunked"} {
		if w := attempt(h, "", func(q *http.Request) { q.Header.Set(k, v) }); w.Code != 202 {
			t.Fatal(w)
		}
	}
	if w := attempt(h, "", func(q *http.Request) { q.TransferEncoding = []string{"chunked"} }); w.Code != 202 {
		t.Fatal(w)
	}
	for _, kind := range []string{"stream", "500", "large", "cancel", "panic"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := wrap(t, &cache{}, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				switch kind {
				case "stream":
					w.Header().Set("Content-Type", "text/event-stream")
					w.(http.Flusher).Flush()
				case "500":
					w.WriteHeader(503)
				case "cancel":
					cancel()
				case "panic":
					panic("handler")
				}
				_, _ = io.WriteString(w, "abc")
			}, r.WithIdempotencyMaxBodyBytes(2))
			for range 2 {
				func() {
					if kind == "panic" {
						defer func() {
							if recover() != "handler" {
								t.Fatal("panic swallowed")
							}
						}()
					}
					w := attempt(h, "", func(q *http.Request) { *q = *q.WithContext(ctx) })
					if kind != "cancel" && (w.Body.String() != "abc" || w.Header().Get("Idempotency-Replayed") != "") {
						t.Fatal(w)
					}
				}()
			}
			if calls != 2 {
				t.Fatalf("executed %d times", calls)
			}
		})
	}
}
func TestIdempotencyMiddleware_FailClosedDefault(t *testing.T) {
	if _, err := r.IdempotencyMiddleware(); err == nil {
		t.Fatal("missing store")
	}
	for _, open := range []bool{false, true} {
		h := wrap(t, &cache{fail: true}, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) }, r.WithIdempotencyFailOpen(open))
		want := 503
		if open {
			want = 202
		}
		if w := attempt(h, "body"); w.Code != want {
			t.Fatal(w)
		}
		if w := attempt(h, "", func(q *http.Request) { q.Header.Del("Idempotency-Key") }); w.Code != 202 {
			t.Fatal(w)
		}
	}
}
func TestIdempotencyTypedReplay(t *testing.T) {
	type result struct{ ID int }
	calls := 0
	mw, err := r.IdempotencyMiddleware(r.WithIdempotencyStore(&cache{}), r.WithIdempotencyResponseFactory(func(string) any { return &result{} }))
	if err != nil {
		t.Fatal(err)
	}
	invoke := mw(func(context.Context, *spi.CallMeta, any) (any, error) { calls++; return &result{calls}, nil })
	m := &spi.CallMeta{Transport: "grpc", Operation: "Create", IdempotencyKey: "key"}
	for range 2 {
		got, err := invoke(t.Context(), m, "req")
		if err != nil || got.(*result).ID != 1 {
			t.Fatalf("got %#v %v", got, err)
		}
	}
	if calls != 1 || m.Metadata["idempotency-replayed"] != "true" {
		t.Fatal(m, calls)
	}
	if _, err := invoke(t.Context(), m, "other"); !errors.Is(err, spi.ErrIdempotencyConflict) {
		t.Fatal(err)
	}
}

type downOnCommit struct{ cache }

func (*downOnCommit) Complete(context.Context, string, string, spi.IdempotencyRecord, time.Duration) error {
	return errors.New("offline")
}
func TestIdempotencyCompleteFailureKeepsLeaseAndDiscardsResponse(t *testing.T) {
	mw, err := r.IdempotencyHTTPMiddleware(r.WithIdempotencyStore(&downOnCommit{}))
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "private")
		w.WriteHeader(201)
		_, _ = io.WriteString(w, "receipt")
	}))
	if w := attempt(h, ""); w.Code != 503 || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "receipt") {
		t.Fatal(w)
	}
	if w := attempt(h, ""); w.Code != 409 {
		t.Fatal(w)
	}
}

func TestIdempotencyMiddleware_IgnoresUntrustedNonHTTPMetadata(t *testing.T) {
	calls := 0
	mw, err := r.IdempotencyMiddleware(
		r.WithIdempotencyStore(&cache{}),
		r.WithIdempotencyResponseFactory(func(string) any { return new(string) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	invoke := mw(func(context.Context, *spi.CallMeta, any) (any, error) {
		calls++
		v := "ok"
		return &v, nil
	})
	m := &spi.CallMeta{
		Transport:      "grpc",
		Operation:      "orders.Create",
		IdempotencyKey: "k1",
		Metadata: map[string]string{
			":method":           "GET",
			":path":             "/fake",
			"accept":            "text/event-stream",
			"upgrade":           "websocket",
			"transfer-encoding": "chunked",
		},
	}
	for range 2 {
		if _, err := invoke(t.Context(), m, "req"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("non-HTTP metadata bypassed idempotency: calls=%d", calls)
	}
	m2 := &spi.CallMeta{Transport: "grpc", Operation: "orders.Other", IdempotencyKey: "k1", Metadata: map[string]string{":path": "/fake"}}
	if _, err := invoke(t.Context(), m2, "req"); !errors.Is(err, spi.ErrIdempotencyConflict) {
		t.Fatalf("expected conflict on different operation despite spoofed :path, got %v", err)
	}
}

func TestIdempotencyMiddleware_FactoryValidationAndKeepLeaseOnMarshalFailure(t *testing.T) {
	store := &cache{}
	mwNil, err := r.IdempotencyMiddleware(r.WithIdempotencyStore(store))
	if err != nil {
		t.Fatal(err)
	}
	m := &spi.CallMeta{Transport: "grpc", Operation: "op", IdempotencyKey: "k-nil"}
	invNil := mwNil(func(context.Context, *spi.CallMeta, any) (any, error) { return map[string]string{"a": "b"}, nil })
	if _, err := invNil(t.Context(), m, "req"); err != nil {
		t.Fatal(err)
	}
	if _, err := invNil(t.Context(), m, "req"); err == nil {
		t.Fatal("expected replay error when factory is nil")
	}
	type badResp struct{ F func() }
	mwBad, err := r.IdempotencyMiddleware(r.WithIdempotencyStore(store), r.WithIdempotencyResponseFactory(func(string) any { return badResp{} }))
	if err != nil {
		t.Fatal(err)
	}
	mBad := &spi.CallMeta{Transport: "grpc", Operation: "op", IdempotencyKey: "k-bad"}
	invBad := mwBad(func(context.Context, *spi.CallMeta, any) (any, error) { return badResp{}, nil })
	if _, err := invBad(t.Context(), mBad, "req"); err == nil {
		t.Fatal("expected marshal error")
	}
	if _, err := invBad(t.Context(), mBad, "req"); !errors.Is(err, spi.ErrIdempotencyInFlight) {
		t.Fatalf("lease released after marshal failure post-commit: %v", err)
	}
	// Oversized RPC response after next succeeds must keep lease too.
	mwBig, err := r.IdempotencyMiddleware(r.WithIdempotencyStore(store), r.WithIdempotencyMaxBodyBytes(4))
	if err != nil {
		t.Fatal(err)
	}
	mBig := &spi.CallMeta{Transport: "grpc", Operation: "op", IdempotencyKey: "k-big"}
	invBig := mwBig(func(context.Context, *spi.CallMeta, any) (any, error) { return "abcdef", nil })
	if _, err := invBig(t.Context(), mBig, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := invBig(t.Context(), mBig, "x"); !errors.Is(err, spi.ErrIdempotencyInFlight) {
		t.Fatalf("lease released after oversized RPC response: %v", err)
	}
	// Non-pointer factory return rejected safely on replay.
	mwNP, err := r.IdempotencyMiddleware(r.WithIdempotencyStore(store), r.WithIdempotencyResponseFactory(func(string) any { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	mNP := &spi.CallMeta{Transport: "grpc", Operation: "op", IdempotencyKey: "k-np"}
	invNP := mwNP(func(context.Context, *spi.CallMeta, any) (any, error) { return 42, nil })
	if _, err := invNP(t.Context(), mNP, "req"); err != nil {
		t.Fatal(err)
	}
	if _, err := invNP(t.Context(), mNP, "req"); err == nil {
		t.Fatal("expected replay error for non-pointer factory return")
	}
}

func TestIdempotencyHTTP_IgnoresInformational1xx(t *testing.T) {
	h := wrap(t, &cache{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "created")
	})
	if w := attempt(h, ""); w.Code != http.StatusCreated {
		t.Fatalf("first status=%d, want 201", w.Code)
	}
	if w := attempt(h, ""); w.Code != http.StatusCreated || w.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay status=%d headers=%v", w.Code, w.Header())
	}
}
