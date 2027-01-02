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

type plainValReq struct {
	Mode string `json:"mode"`
}

func (r *plainValReq) Validate() error {
	switch r.Mode {
	case "plain":
		return errors.New("bad combination")
	case "cancel":
		return context.Canceled
	case "deadline":
		return context.DeadlineExceeded
	default:
		return nil
	}
}

type ctxValReq struct {
	Mode string `json:"mode"`
}

func (r *ctxValReq) ValidateWithContext(context.Context) error {
	switch r.Mode {
	case "deadline":
		return context.DeadlineExceeded
	case "secret":
		return errors.New("postgres://admin:secret")
	default:
		return nil
	}
}

type nestedSecretVal struct {
	Mode string `json:"mode"`
}

func (n *nestedSecretVal) Validate() error {
	if n.Mode == "unavail" {
		return contract.NewError(contract.KindUnavailable, "REDIS_DOWN", "redis://secret")
	}
	return nil
}

func (n *nestedSecretVal) ValidateWithContext(context.Context) error {
	switch n.Mode {
	case "deadline":
		return context.DeadlineExceeded
	case "infra":
		return errors.New("mysql://root:hunter2")
	default:
		return nil
	}
}

type deadlineCheckWriter struct {
	*httptest.ResponseRecorder
	cleared bool
}

func (w *deadlineCheckWriter) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		w.cleared = true
	}
	return nil
}

func TestV17BindingValidationCSRFAndLifecycleRegressions(t *testing.T) {
	t.Run("zero-byte body CSRF content-type check", func(t *testing.T) {
		type Req struct {
			Name string `json:"name"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/j", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Put(s, "/j", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Patch(s, "/j", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Get(s, "/j", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch} {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, httptest.NewRequest(method, "/j", http.NoBody))
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("%s empty body without Content-Type = %d, want 415", method, rec.Code)
			}
			recOK := httptest.NewRecorder()
			reqOK := httptest.NewRequest(method, "/j", http.NoBody)
			reqOK.Header.Set("Content-Type", "application/json")
			s.ServeHTTP(recOK, reqOK)
			if recOK.Code != http.StatusNoContent {
				t.Errorf("%s empty body with JSON Content-Type = %d, want 204", method, recOK.Code)
			}
		}
		reqGetBad := httptest.NewRequest(http.MethodGet, "/j", http.NoBody)
		reqGetBad.Header.Set("Content-Type", "text/plain")
		recGetBad := httptest.NewRecorder()
		s.ServeHTTP(recGetBad, reqGetBad)
		if recGetBad.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("GET with text/plain = %d, want 415", recGetBad.Code)
		}
		recGetOK := httptest.NewRecorder()
		s.ServeHTTP(recGetOK, httptest.NewRequest(http.MethodGet, "/j", http.NoBody))
		if recGetOK.Code != http.StatusNoContent {
			t.Fatalf("GET empty body without Content-Type = %d, want 204", recGetOK.Code)
		}
	})

	t.Run("five binding edge cases and validate bounds", func(t *testing.T) {
		// (a) nested json:"-" never validated.
		type InnerSkip struct {
			Secret string `json:"-" validate:"required"`
			OK     string `json:"ok"`
		}
		type SkipReq struct {
			Inner InnerSkip `json:"inner"`
		}
		sSkip, _ := httpx.New()
		httpx.Post(sSkip, "/skip", func(context.Context, SkipReq) (httpx.Empty, error) {
			return httpx.Empty{}, nil
		}, httpx.Public())
		req := httptest.NewRequest(http.MethodPost, "/skip", strings.NewReader(`{"inner":{"ok":"yes"}}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		sSkip.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("nested json:\"-\" was validated: %d %s", rec.Code, rec.Body)
		}

		// (b) default on JSON field, (c) misplaced tag in nested struct, (e) bad route pattern,
		// plus underscore and impossible numeric bounds.
		type DefJSON struct {
			Name string `json:"name" default:"x"`
		}
		type NestedBadTag struct {
			Child struct {
				ID string `query:"id"`
			} `json:"child"`
		}
		type UnderBound struct {
			N int `json:"n" validate:"gt=1_000"`
		}
		type CrossBound struct {
			N int `json:"n" validate:"gt=10,lt=5"`
		}
		type EqStrictBound struct {
			N int `json:"n" validate:"gt=5,lte=5"`
		}
		type EqInclBound struct {
			N int `json:"n" validate:"gte=5,lte=5"`
		}
		for name, fn := range map[string]func(*httpx.Server){
			"json default": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, DefJSON) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"nested source tag": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, NestedBadTag) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"no slash pattern": func(sv *httpx.Server) {
				httpx.Get(sv, "noslash", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"space pattern": func(sv *httpx.Server) {
				httpx.Get(sv, "/bad path", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"underscore bound": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, UnderBound) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"gt10 lt5": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, CrossBound) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
			"gt5 lte5": func(sv *httpx.Server) {
				httpx.Post(sv, "/x", func(context.Context, EqStrictBound) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
			},
		} {
			sv, _ := httpx.New()
			fn(sv)
			if err := sv.Build(); err == nil {
				t.Errorf("%s: expected Build error", name)
			}
		}
		svOK, _ := httpx.New()
		httpx.Post(svOK, "/x", func(context.Context, EqInclBound) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		if err := svOK.Build(); err != nil {
			t.Fatalf("gte=5,lte=5 should build: %v", err)
		}

		// (d) invalid UTF-8 rejected in path/query/header string and []string.
		type UTF8Req struct {
			P    string   `path:"p" json:"-"`
			Q    string   `query:"q" json:"-"`
			Tags []string `query:"tag" json:"-"`
			H    string   `header:"X-Val" json:"-"`
		}
		svUTF, _ := httpx.New()
		httpx.Get(svUTF, "/u/{p}", func(context.Context, UTF8Req) (httpx.Empty, error) {
			return httpx.Empty{}, nil
		}, httpx.Public())
		uReq := httptest.NewRequest(http.MethodGet, "/u/ok?q=%ff&tag=ok&tag=%fe", nil)
		uReq.Header.Set("X-Val", string([]byte{0xff}))
		uRec := httptest.NewRecorder()
		svUTF.ServeHTTP(uRec, uReq)
		if uRec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid UTF-8 = %d %s, want 422", uRec.Code, uRec.Body)
		}
		body := uRec.Body.String()
		for _, f := range []string{`"q"`, `"tag"`, `"X-Val"`} {
			if !strings.Contains(body, f) {
				t.Errorf("missing UTF-8 violation for %s: %s", f, body)
			}
		}
	})

	t.Run("custom validator propagation and redaction", func(t *testing.T) {
		type NestedWrap struct {
			Item nestedSecretVal `json:"item"`
		}
		s, _ := httpx.New()
		httpx.Post(s, "/pv", func(context.Context, plainValReq) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Post(s, "/cv", func(context.Context, ctxValReq) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Post(s, "/nv", func(context.Context, NestedWrap) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		for _, tc := range []struct {
			path, body string
			want       int
			forbid     string
		}{
			{"/pv", `{"mode":"plain"}`, http.StatusUnprocessableEntity, ""},
			{"/pv", `{"mode":"cancel"}`, 499, ""},
			{"/pv", `{"mode":"deadline"}`, http.StatusGatewayTimeout, ""},
			{"/cv", `{"mode":"deadline"}`, http.StatusGatewayTimeout, ""},
			{"/cv", `{"mode":"secret"}`, http.StatusInternalServerError, "secret"},
			{"/nv", `{"item":{"mode":"unavail"}}`, http.StatusUnprocessableEntity, "secret"},
			{"/nv", `{"item":{"mode":"deadline"}}`, http.StatusGatewayTimeout, ""},
			{"/nv", `{"item":{"mode":"infra"}}`, http.StatusUnprocessableEntity, "hunter2"},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("%s %s = %d %s, want %d", tc.path, tc.body, rec.Code, rec.Body, tc.want)
			}
			if tc.forbid != "" && strings.Contains(rec.Body.String(), tc.forbid) {
				t.Errorf("%s %s leaked %q: %s", tc.path, tc.body, tc.forbid, rec.Body)
			}
		}
	})

	t.Run("Serve Drain rollback race, duplicate Serve, SSE deadline clear, docs, callMeta", func(t *testing.T) {
		s0, _ := httpx.New()
		if err := s0.Serve(t.Context()); err == nil || !strings.Contains(err.Error(), "before Bind") {
			t.Fatalf("Serve before Bind = %v", err)
		}
		s1, _ := httpx.New(httpx.WithAddr("127.0.0.1:0"))
		if _, err := s1.Bind(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s1.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s1.Serve(t.Context()); err != nil {
			t.Fatalf("Serve after rollback Drain = %v, want nil", err)
		}
		s2, _ := httpx.New(httpx.WithAddr("127.0.0.1:0"))
		if _, err := s2.Bind(t.Context()); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s2.Serve(t.Context()) }()
		time.Sleep(20 * time.Millisecond)
		if err := s2.Serve(t.Context()); err == nil || !strings.Contains(err.Error(), "already called") {
			t.Fatalf("duplicate Serve = %v, want already called", err)
		}
		_ = s2.Drain(t.Context())
		if err := <-done; err != nil {
			t.Fatalf("first Serve = %v", err)
		}

		if err := httpx.WriteSSE(t.Context(), nil, make(chan httpx.SSEEvent)); err == nil {
			t.Fatal("WriteSSE(nil) should error")
		}
		dw := &deadlineCheckWriter{ResponseRecorder: httptest.NewRecorder()}
		src := make(chan httpx.SSEEvent)
		close(src)
		if err := httpx.WriteSSE(t.Context(), dw, src); err != nil || !dw.cleared {
			t.Fatalf("WriteSSE did not clear write deadline: cleared=%v err=%v", dw.cleared, err)
		}

		var gotDocsPrincipal bool
		docs := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, gotDocsPrincipal = contract.PrincipalFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		})
		sDocs, err := httpx.New(httpx.WithDocsEnabled(true), httpx.WithDocsHandler(docs))
		if err != nil {
			t.Fatal(err)
		}
		dReq := httptest.NewRequestWithContext(
			contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "stale"}),
			http.MethodGet, "/docs", nil,
		)
		dRec := httptest.NewRecorder()
		sDocs.ServeHTTP(dRec, dReq)
		if dRec.Code != http.StatusOK || gotDocsPrincipal {
			t.Fatalf("/docs code=%d principalLeaked=%v", dRec.Code, gotDocsPrincipal)
		}
		pRec := httptest.NewRecorder()
		sDocs.ServeHTTP(pRec, httptest.NewRequest(http.MethodPost, "/docs", nil))
		if pRec.Code != http.StatusMethodNotAllowed || !strings.Contains(pRec.Header().Get("Allow"), "GET") {
			t.Fatalf("POST /docs = %d Allow=%q, want 405 GET", pRec.Code, pRec.Header().Get("Allow"))
		}

		var customDocsHit bool
		sDocsTree, _ := httpx.New(httpx.WithDocsEnabled(true), httpx.WithDocsHandler(docs))
		sDocsTree.Mount("/docs/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			customDocsHit = true
			w.WriteHeader(http.StatusTeapot)
		}), httpx.Public())
		tRec := httptest.NewRecorder()
		sDocsTree.ServeHTTP(tRec, httptest.NewRequest(http.MethodGet, "/docs", nil))
		isRedirect := tRec.Code == http.StatusMovedPermanently || tRec.Code == http.StatusTemporaryRedirect
		if customDocsHit || !isRedirect || tRec.Header().Get("Location") != "/docs/" {
			t.Fatalf("builtin /docs shadowed user /docs/: code=%d loc=%q hit=%v",
				tRec.Code, tRec.Header().Get("Location"), customDocsHit)
		}

		var gotMeta *spi.CallMeta
		sAuth, err := httpx.New(
			httpx.WithAuthScheme(
				contract.AuthScheme{Name: "custom", Type: "apiKey", In: "header", HeaderName: "X-Custom-Auth"},
				stubVerifier{fn: func(context.Context, *http.Request) (contract.Principal, error) {
					return contract.Principal{Subject: "u"}, nil
				}},
			),
			httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
				return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
					gotMeta = m
					return next(ctx, m, in)
				}
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		sAuth.Raw(http.MethodGet, "/m", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), httpx.RequireAuth(), httpx.UseAuthScheme("custom"))
		mReq := httptest.NewRequest(http.MethodGet, "/m", nil)
		mReq.Header.Set("X-Custom-Auth", "top-secret")
		mReq.Header.Set("X-Visible", "yes")
		sAuth.ServeHTTP(httptest.NewRecorder(), mReq)
		if _, leaked := gotMeta.Metadata["x-custom-auth"]; leaked {
			t.Fatalf("callMeta leaked custom auth header: %+v", gotMeta.Metadata)
		}
		if gotMeta.Metadata["x-visible"] != "yes" {
			t.Fatalf("callMeta missing x-visible: %+v", gotMeta.Metadata)
		}
	})
}

func TestAuthGateCanceledAndUnavailableCodes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantHTTP int
		wantCode string
	}{
		{"canceled", context.Canceled, 499, "REQUEST_CANCELED"},
		{"deadline", context.DeadlineExceeded, http.StatusGatewayTimeout, "GATEWAY_TIMEOUT"},
		{"unavailable", contract.NewError(contract.KindUnavailable, "DB_DOWN", "secret"), 503, "SERVICE_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := httpx.New(httpx.WithAuthVerifier(stubVerifier{
				fn: func(context.Context, *http.Request) (contract.Principal, error) {
					return contract.Principal{}, tc.err
				},
			}))
			if err != nil {
				t.Fatal(err)
			}
			s.Raw(http.MethodGet, "/p", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
				httpx.RequireAuth())
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))
			if rec.Code != tc.wantHTTP {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantHTTP, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("body = %s, want code %q", rec.Body.String(), tc.wantCode)
			}
		})
	}
}
