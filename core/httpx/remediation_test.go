package httpx_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestServeDrainPreservesInFlightAndCancelsSSEOnExpiry(t *testing.T) {
	s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithWriteTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	inFlightStarted := make(chan struct{})
	s.Raw(http.MethodGet, "/slow", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inFlightStarted)
		time.Sleep(150 * time.Millisecond)
		if err := r.Context().Err(); err != nil {
			t.Errorf("in-flight request context canceled during Drain: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}), httpx.Public())

	addr, err := s.Bind(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- s.Serve(t.Context()) }()

	respCh := make(chan int, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + addr.Addr + "/slow")
		if err != nil {
			errCh <- err
			return
		}
		_ = resp.Body.Close()
		respCh <- resp.StatusCode
	}()

	select {
	case <-inFlightStarted:
	case <-time.After(time.Second):
		t.Fatal("in-flight request never started")
	}

	dctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := s.Drain(dctx); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if err := <-serveDone; err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	select {
	case err := <-errCh:
		t.Fatalf("HTTP client failed: %v", err)
	case code := <-respCh:
		if code != http.StatusOK {
			t.Fatalf("got status %d, want 200", code)
		}
	case <-time.After(time.Second):
		t.Fatal("client response timed out")
	}

	// SSE request must still see context cancellation when Drain expires.
	s2, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithWriteTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	sseStarted := make(chan struct{})
	sseDone := make(chan error, 1)
	s2.Mount("/sse/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(sseStarted)
		sseDone <- httpx.WriteSSE(r.Context(), w, make(chan httpx.SSEEvent))
	}), httpx.Public())
	addr2, err := s2.Bind(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s2.Serve(t.Context()) }()
	go func() {
		resp, err := http.Get("http://" + addr2.Addr + "/sse/")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-sseStarted:
	case <-time.After(time.Second):
		t.Fatal("SSE handler never started")
	}
	shortCtx, shortCancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer shortCancel()
	_ = s2.Drain(shortCtx)
	select {
	case err := <-sseDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SSE err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not exit after Drain timeout")
	}
}

func TestBindNilNoFDLeakAndPostBuildRegistration(t *testing.T) {
	s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bind(nil); err == nil {
		t.Fatal("expected error for Bind(nil)")
	}
	// Must still be bindable (no listener leaked, not marked bound).
	addr, err := s.Bind(t.Context())
	if err != nil {
		t.Fatalf("Bind after Bind(nil) failed: %v", err)
	}
	_ = addr
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}

	s2, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Build(); err != nil {
		t.Fatal(err)
	}
	s2.Raw(http.MethodGet, "/late", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
	if err := s2.Build(); err == nil || !strings.Contains(err.Error(), "after Build") {
		t.Fatalf("expected post-build registration error, got %v", err)
	}

	// Concurrent route/group registration must be race-free.
	s3, _ := httpx.New()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			g := s3.Group("/g", nil)
			g.UsePostAuth(nil)
			s3.Raw("bad", "/x", nil)
		})
	}
	wg.Wait()
	if err := s3.Build(); err == nil {
		t.Fatal("expected build errors from invalid concurrent registrations")
	}
}

func TestMaxBodyBytesZeroWithoutServerMwAndRecordPrincipal(t *testing.T) {
	var logBuf syncBuffer
	var postAuthCalls, invokerCalls int
	s, err := httpx.New(
		httpx.WithMaxBodyBytes(4),
		httpx.WithLogger(slog.New(slog.NewJSONHandler(&logBuf, nil))),
		httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				postAuthCalls++
				next.ServeHTTP(w, r)
			})
		}),
		httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
				invokerCalls++
				return next(ctx, m, in)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	s.Mount("/stream/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("unexpected body limit error: %v", err)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		httpx.RecordPrincipal(r.Context(), contract.Principal{Subject: "rpc-user"})
		_, _ = w.Write(body)
	}), httpx.Public(), httpx.MaxBodyBytes(0), httpx.WithoutServerMiddleware())

	payload := strings.Repeat("a", 64)
	req := httptest.NewRequest(http.MethodPost, "/stream/svc/m", strings.NewReader(payload))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != payload {
		t.Fatalf("got %d len=%d, want 200 len=%d", rec.Code, rec.Body.Len(), len(payload))
	}
	if postAuthCalls != 0 || invokerCalls != 0 {
		t.Fatalf("server middleware ran despite WithoutServerMiddleware: post=%d inv=%d", postAuthCalls, invokerCalls)
	}
	if !strings.Contains(logBuf.String(), `"principal":"rpc-user"`) {
		t.Fatalf("access log missing recorded principal: %s", logBuf.String())
	}
}

func TestGroupMountTrailingSlashAndBuiltinRoutesAndRedirects(t *testing.T) {
	var healthzPat, docsPat string
	docs := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		docsPat = httpx.RoutePattern(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	var logBuf syncBuffer
	s, err := httpx.New(
		httpx.WithLogger(slog.New(slog.NewJSONHandler(&logBuf, nil))),
		httpx.WithDocsEnabled(true),
		httpx.WithDocsHandler(docs),
		httpx.WithMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					r = r.WithContext(contract.ContextWithTenant(r.Context(), "stale"))
				}
				next.ServeHTTP(w, r)
				if r.URL.Path == "/healthz" {
					healthzPat = httpx.RoutePattern(r.Context())
				}
			})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	s.Group("/api/v1").Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	}), httpx.Public())
	s.Raw(http.MethodGet, "/files/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	}), httpx.Public())

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hello", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "/api/v1/hello" {
		t.Fatalf("Group.Mount(\"/\") failed subtree match: %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || healthzPat != "/healthz" {
		t.Fatalf("/healthz pat=%q code=%d", healthzPat, rec.Code)
	}
	if !strings.Contains(logBuf.String(), `"route":"/healthz"`) {
		t.Fatalf("/healthz access log missing route: %s", logBuf.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs", nil))
	if rec.Code != http.StatusOK || docsPat != "/docs" {
		t.Fatalf("/docs pat=%q code=%d", docsPat, rec.Code)
	}

	// Unclean path redirect when pat == "" must redirect instead of returning 404.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing//path", nil))
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/missing/path" {
		t.Fatalf("expected 307 canonical redirect, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCallMetaRedactsSensitiveHeaders(t *testing.T) {
	var gotMeta *spi.CallMeta
	s, err := httpx.New(httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			gotMeta = m
			return next(ctx, m, in)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(http.MethodGet, "/meta", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), httpx.Public())
	req := httptest.NewRequest(http.MethodGet, "/meta", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Cookie", "sid=secret")
	req.Header.Set("Proxy-Authorization", "Basic secret")
	req.Header.Set("X-API-Key", "k-secret")
	req.Header.Set("X-Safe", "ok")
	s.ServeHTTP(httptest.NewRecorder(), req)
	for _, sensitive := range []string{"authorization", "cookie", "proxy-authorization", "x-api-key"} {
		if _, exists := gotMeta.Metadata[sensitive]; exists {
			t.Fatalf("CallMeta.Metadata leaked %q", sensitive)
		}
	}
	if gotMeta.Metadata["x-safe"] != "ok" {
		t.Fatalf("CallMeta missing x-safe: %+v", gotMeta.Metadata)
	}
}

func TestAuthGateTimeoutAndAbortAccessLog(t *testing.T) {
	var logBuf syncBuffer
	v := stubVerifier{fn: func(context.Context, *http.Request) (contract.Principal, error) {
		return contract.Principal{}, context.DeadlineExceeded
	}}
	s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewJSONHandler(&logBuf, nil))), httpx.WithAuthVerifier(v))
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(http.MethodGet, "/auth", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.RequireAuth())
	s.Raw(http.MethodGet, "/abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}), httpx.Public())

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth", nil))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on verifier DeadlineExceeded, got %d %s", rec.Code, rec.Body)
	}

	func() {
		defer func() { _ = recover() }()
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
	if !strings.Contains(logBuf.String(), `"status":0`) || strings.Contains(logBuf.String(), `"path":"/abort","route":"/abort","principal":"","status":200`) {
		t.Fatalf("ErrAbortHandler logged bogus status: %s", logBuf.String())
	}
}

type bothValReq struct {
	Name string `json:"name"`
}

var bothValCalls struct {
	mu    sync.Mutex
	calls []string
}

func (r *bothValReq) Validate() error {
	bothValCalls.mu.Lock()
	bothValCalls.calls = append(bothValCalls.calls, "v:"+r.Name)
	bothValCalls.mu.Unlock()
	return nil
}

func (r *bothValReq) ValidateWithContext(context.Context) error {
	bothValCalls.mu.Lock()
	bothValCalls.calls = append(bothValCalls.calls, "vc:"+r.Name)
	bothValCalls.mu.Unlock()
	return nil
}

type nestedValItem struct {
	Code string `json:"code"`
}

func (n *nestedValItem) Validate() error {
	if n.Code == "bad" {
		return errors.New("forbidden code")
	}
	return nil
}

func TestBindAndValidateRegressions(t *testing.T) {
	t.Run("whitespace-only JSON rejected for known and unknown Content-Length", func(t *testing.T) {
		type Req struct {
			A string `json:"a"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/j", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		for _, cl := range []int64{3, -1} {
			req := httptest.NewRequest(http.MethodPost, "/j", strings.NewReader("   "))
			req.ContentLength = cl
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_JSON") {
				t.Fatalf("cl=%d got %d %s", cl, rec.Code, rec.Body)
			}
		}
	})

	t.Run("json dash on bound field avoids false collision", func(t *testing.T) {
		type Req struct {
			PathID string `path:"id" json:"-"`
			Label  string `json:"pathid"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/items/{id}", func(_ context.Context, r Req) (Req, error) { return r, nil }, httpx.Public())
		if err := s.Build(); err != nil {
			t.Fatalf("unexpected collision error: %v", err)
		}
	})

	t.Run("absent vs empty query, no cascading violation, sanitized strconv", func(t *testing.T) {
		type Req struct {
			Count int     `query:"count" default:"5" validate:"min=1"`
			Note  *string `query:"note"`
		}
		s, _ := httpx.New()
		httpx.Get(s, "/q", func(_ context.Context, r Req) (map[string]any, error) {
			hasNote := r.Note != nil
			note := ""
			if hasNote {
				note = *r.Note
			}
			return map[string]any{"count": r.Count, "hasNote": hasNote, "note": note}, nil
		}, httpx.Public())

		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/q?note=", nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"count":5`) || !strings.Contains(rec.Body.String(), `"hasNote":true`) {
			t.Fatalf("absent/empty query mismatch: %d %s", rec.Code, rec.Body)
		}

		rec2 := httptest.NewRecorder()
		s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/q?count=abc", nil))
		body := rec2.Body.String()
		if rec2.Code != 422 || strings.Contains(body, "strconv") || strings.Contains(body, `"rule":"min"`) {
			t.Fatalf("expected single sanitized type error without min cascade: %d %s", rec2.Code, body)
		}
	})

	t.Run("anonymous time.Time is not flattened", func(t *testing.T) {
		type Req struct {
			time.Time
		}
		s, _ := httpx.New()
		httpx.Post(s, "/tm", func(_ context.Context, r Req) (string, error) {
			return r.Time.Format(time.RFC3339), nil
		}, httpx.Public())
		if len(s.Endpoints()[0].Fields) != 1 {
			t.Fatalf("expected embedded time.Time field preserved, got %+v", s.Endpoints()[0].Fields)
		}
	})

	t.Run("recursive node validates past depth 0 and nested custom validator runs", func(t *testing.T) {
		type Node struct {
			Name string `json:"name" validate:"required"`
			Next *Node  `json:"next"`
		}
		type Req struct {
			Root Node          `json:"root"`
			Item nestedValItem `json:"item"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/tree", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		req := httptest.NewRequest(http.MethodPost, "/tree", strings.NewReader(`{"root":{"name":"a","next":{"name":"b","next":{"name":""}}},"item":{"code":"bad"}}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != 422 || !strings.Contains(body, "root.next.next.name") || !strings.Contains(body, "forbidden code") {
			t.Fatalf("got %d %s", rec.Code, body)
		}
	})

	t.Run("pointer string required/omitempty unified and invalid bounds/emails rejected", func(t *testing.T) {
		type Req struct {
			ReqPtr *string `json:"req_ptr" validate:"required"`
			OptPtr *string `json:"opt_ptr" validate:"omitempty,email"`
			Email  string  `json:"email" validate:"omitempty,email"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/ptr", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		req := httptest.NewRequest(http.MethodPost, "/ptr", strings.NewReader(`{"req_ptr":"","opt_ptr":"","email":"a@bad_dom.com"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != 422 || !strings.Contains(body, "req_ptr") || strings.Contains(body, "opt_ptr") || !strings.Contains(body, `"email"`) {
			t.Fatalf("got %d %s", rec.Code, body)
		}

		type BadMin struct {
			S string `json:"s" validate:"min=-1"`
		}
		type BadFrac struct {
			S string `json:"s" validate:"min=1.5"`
		}
		type BadRange struct {
			S string `json:"s" validate:"min=5,max=2"`
		}
		for name, reg := range map[string]func(*httpx.Server){
			"neg": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, BadMin) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"frac": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, BadFrac) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"range": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, BadRange) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
		} {
			sv, _ := httpx.New()
			reg(sv)
			if err := sv.Build(); err == nil {
				t.Errorf("%s: expected Build error", name)
			}
		}
	})

	t.Run("WriteSSE nil ctx and non-flushing writer", func(t *testing.T) {
		if err := httpx.WriteSSE(nil, httptest.NewRecorder(), make(chan httpx.SSEEvent)); err == nil {
			t.Fatal("expected error for nil ctx")
		}
		src := make(chan httpx.SSEEvent, 2)
		src <- httpx.SSEEvent{Data: "1"}
		src <- httpx.SSEEvent{Data: "2"}
		close(src)
		if err := httpx.WriteSSE(t.Context(), nonFlushWriter{header: make(http.Header)}, src); err != nil {
			t.Fatalf("non-flushing writer failed: %v", err)
		}
	})
}

type nonFlushWriter struct{ header http.Header }

func (w nonFlushWriter) Header() http.Header       { return w.header }
func (nonFlushWriter) WriteHeader(int)             {}
func (nonFlushWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestBothCustomValidatorsRun(t *testing.T) {
	bothValCalls.mu.Lock()
	bothValCalls.calls = nil
	bothValCalls.mu.Unlock()
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/both", func(context.Context, bothValReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	req := httptest.NewRequest(http.MethodPost, "/both", strings.NewReader(`{"name":"ok"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	bothValCalls.mu.Lock()
	got := strings.Join(bothValCalls.calls, ",")
	bothValCalls.mu.Unlock()
	if got != "v:ok,vc:ok" {
		t.Fatalf("expected both Validator and ValidatorCtx to run, got %q", got)
	}
}
