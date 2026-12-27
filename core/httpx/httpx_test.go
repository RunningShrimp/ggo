package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// Compile-time contract assertion: *httpx.Server implements host.Transport.
var _ host.Transport = (*httpx.Server)(nil)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type stubVerifier struct {
	fn func(ctx context.Context, r *http.Request) (contract.Principal, error)
}

func (v stubVerifier) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	return v.fn(ctx, r)
}

type customEnvelopeCodec struct{}

func (customEnvelopeCodec) Encode(w http.ResponseWriter, _ *http.Request, status int, payload any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": payload})
}

type customErrorCodec struct{}

func (customErrorCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, reqID, _ string) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(map[string]any{"code": status, "err": ce.Code(), "req": reqID})
}

func TestUnifiedTagsAndBinding(t *testing.T) {
	type Req struct {
		ID       string        `path:"id" validate:"required"`
		Page     int           `query:"page" default:"1" validate:"min=1,max=100"`
		Key      string        `header:"X-Key" validate:"required"`
		Timeout  time.Duration `query:"timeout" default:"2s"`
		ClientIP netip.Addr    `query:"ip"`
		SKU      string        `json:"sku" validate:"required,min=2,max=5"`
		Tags     []string      `query:"tag"`
	}
	type Resp struct {
		ID       string   `json:"id"`
		Page     int      `json:"page"`
		Key      string   `json:"key"`
		Timeout  string   `json:"timeout"`
		ClientIP string   `json:"client_ip"`
		SKU      string   `json:"sku"`
		Tags     []string `json:"tags"`
	}

	s, err := httpx.New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	httpx.Post(s, "/items/{id}", func(_ context.Context, req Req) (Resp, error) {
		return Resp{
			ID:       req.ID,
			Page:     req.Page,
			Key:      req.Key,
			Timeout:  req.Timeout.String(),
			ClientIP: req.ClientIP.String(),
			SKU:      req.SKU,
			Tags:     req.Tags,
		}, nil
	}, httpx.Public())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/items/abc?ip=10.0.0.1&tag=a&tag=b", strings.NewReader(`{"sku":"你好"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Key", "k1")
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got Resp
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ID != "abc" || got.Page != 1 || got.Key != "k1" || got.Timeout != "2s" || got.ClientIP != "10.0.0.1" || got.SKU != "你好" || len(got.Tags) != 2 {
		t.Fatalf("unexpected resp: %+v", got)
	}
	// Check security headers.
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("X-Frame-Options") != "DENY" ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing security headers: %v", rec.Header())
	}
}

func TestValidationSemantics(t *testing.T) {
	t.Run("byte array required zero and non-zero", func(t *testing.T) {
		type Req struct {
			Flag [1]byte `json:"flag" validate:"required"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/flag", func(_ context.Context, r Req) (httpx.Empty, error) {
			return httpx.Empty{}, nil
		}, httpx.Public())

		rec0 := httptest.NewRecorder()
		req0 := httptest.NewRequest(http.MethodPost, "/flag", strings.NewReader(`{"flag":[0]}`))
		req0.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec0, req0)
		if rec0.Code != http.StatusUnprocessableEntity {
			t.Fatalf("[0] expected 422, got %d body=%s", rec0.Code, rec0.Body.String())
		}

		rec1 := httptest.NewRecorder()
		req1 := httptest.NewRequest(http.MethodPost, "/flag", strings.NewReader(`{"flag":[1]}`))
		req1.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusNoContent {
			t.Fatalf("[1] expected 204, got %d body=%s", rec1.Code, rec1.Body.String())
		}
	})

	t.Run("dive recursive, pointers, rune length, zero numeric, url", func(t *testing.T) {
		type Item struct {
			Name string `json:"name" validate:"required,min=2"`
		}
		type Req struct {
			Labels []string `json:"labels" validate:"dive,min=3"`
			Items  []Item   `json:"items" validate:"dive"`
			Count  int      `json:"count" validate:"gt=0"`
			Opt    *int     `json:"opt" validate:"gt=0"`
			OptStr *string  `json:"opt_str" validate:"url"`
			Title  string   `json:"title" validate:"min=2,max=2"`
			Link   string   `json:"link" validate:"url"`
			Status string   `json:"status" validate:"oneof=open|closed"`
			ID     string   `json:"id" validate:"uuid"`
			Email  string   `json:"email" validate:"email"`
			When   string   `json:"when" validate:"datetime"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/v", func(_ context.Context, r Req) (httpx.Empty, error) {
			return httpx.Empty{}, nil
		}, httpx.Public())

		// Zero count must NOT be skipped by gt=0; invalid label, item, url, rune len must fail.
		bad := `{"labels":["ok"],"items":[{"name":"a"}],"count":0,"title":"你好啊","link":"ftp://x","status":"bad","id":"nope","email":"bad","when":"nope"}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v", strings.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{"labels[0]", "items[0].name", "count", "title", "link", "status", "id", "email", "when"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing violation for %q in %s", want, body)
			}
		}

		// Valid payload with nil pointers and 2-rune CJK string.
		good := `{"labels":["abc"],"items":[{"name":"ok"}],"count":1,"title":"你好","link":"https://example.com/a","status":"open","id":"550e8400-e29b-41d4-a716-446655440000","email":"a@b.com","when":"2026-12-26T12:00:00Z"}`
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/v", strings.NewReader(good))
		req2.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusNoContent {
			t.Fatalf("expected 204, got %d body=%s", rec2.Code, rec2.Body.String())
		}

		// Non-nil pointer with invalid value must fail.
		badPtr := `{"labels":["abc"],"items":[{"name":"ok"}],"count":1,"opt":0,"opt_str":"javascript:alert(1)","title":"你好","link":"https://example.com/a","status":"open","id":"550e8400-e29b-41d4-a716-446655440000","email":"a@b.com","when":"2026-12-26T12:00:00Z"}`
		rec3 := httptest.NewRecorder()
		req3 := httptest.NewRequest(http.MethodPost, "/v", strings.NewReader(badPtr))
		req3.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for bad pointers, got %d body=%s", rec3.Code, rec3.Body.String())
		}
	})
}

func TestFailFastStartupValidation(t *testing.T) {
	t.Run("SIGSEGV regression time.Time with datetime fails startup", func(t *testing.T) {
		type Req struct {
			CreatedAt time.Time `json:"created_at" validate:"datetime"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/t", func(_ context.Context, _ Req) (httpx.Empty, error) {
			return httpx.Empty{}, nil
		}, httpx.Public())
		if err := s.Build(); err == nil {
			t.Fatal("expected Build error for time.Time with validate:datetime")
		}
	})

	t.Run("reject NaN and Inf numeric rules", func(t *testing.T) {
		cases := []string{
			"min=NaN", "max=+Inf", "gt=-Inf", "gte=NaN", "lt=+Inf", "lte=-Inf",
		}
		for _, rule := range cases {
			s, err := httpx.New()
			if err != nil {
				t.Fatal(err)
			}
			// Build via tag-specific struct helper.
			err = registerBadRule(s, rule)
			if err == nil {
				t.Errorf("rule %q expected startup error", rule)
			}
		}
	})

	t.Run("empty oneof, bad default, conflict tags, nil handler, bad Raw method, RequirePerm empty, missing verifier", func(t *testing.T) {
		type BadOneOf struct {
			S string `json:"s" validate:"oneof=a||b"`
		}
		type BadDefault struct {
			N int `query:"n" default:"notint"`
		}
		type ConflictTag struct {
			ID string `path:"id" json:"id"`
		}
		type UnknownRule struct {
			S string `json:"s" validate:"bogus"`
		}

		// nil option & nil middleware & timeout < 1ms & duplicate scheme.
		if _, err := httpx.New(nil); err == nil {
			t.Error("expected error for nil option")
		}
		if _, err := httpx.New(httpx.WithMiddleware(nil)); err == nil {
			t.Error("expected error for nil middleware")
		}
		if _, err := httpx.New(httpx.WithTimeout(500 * time.Microsecond)); err == nil {
			t.Error("expected error for timeout < 1ms")
		}
		scheme := contract.AuthScheme{Name: "jwt", Type: "http", Scheme: "bearer"}
		v := stubVerifier{fn: func(context.Context, *http.Request) (contract.Principal, error) {
			return contract.Principal{Subject: "u1"}, nil
		}}
		if _, err := httpx.New(httpx.WithAuthScheme(scheme, v), httpx.WithAuthScheme(scheme, v)); err == nil {
			t.Error("expected error for duplicate auth scheme across calls")
		}

		checkBuildFails := func(name string, fn func(*httpx.Server)) {
			t.Helper()
			s, err := httpx.New()
			if err != nil {
				t.Fatalf("%s: New: %v", name, err)
			}
			fn(s)
			if err := s.Build(); err == nil {
				t.Errorf("%s: expected Build error", name)
			}
		}

		checkBuildFails("BadOneOf", func(s *httpx.Server) {
			httpx.Post(s, "/a", func(context.Context, BadOneOf) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		})
		checkBuildFails("BadDefault", func(s *httpx.Server) {
			httpx.Get(s, "/b", func(context.Context, BadDefault) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		})
		checkBuildFails("ConflictTag", func(s *httpx.Server) {
			httpx.Post(s, "/c/{id}", func(context.Context, ConflictTag) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		})
		checkBuildFails("UnknownRule", func(s *httpx.Server) {
			httpx.Post(s, "/d", func(context.Context, UnknownRule) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		})
		checkBuildFails("NilHandler", func(s *httpx.Server) {
			httpx.Get[httpx.Empty, httpx.Empty](s, "/e", nil, httpx.Public())
		})
		checkBuildFails("EmptyRawMethod", func(s *httpx.Server) {
			s.Raw("", "/f", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		})
		checkBuildFails("LowerRawMethod", func(s *httpx.Server) {
			s.Raw("get", "/g", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		})
		checkBuildFails("EmptyRequirePerm", func(s *httpx.Server) {
			httpx.Get(s, "/h", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.RequirePerm(""))
		})
		checkBuildFails("ProtectedWithoutVerifier", func(s *httpx.Server) {
			httpx.Get(s, "/i", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.RequireAuth())
		})
	})
}

func registerBadRule(s *httpx.Server, rule string) error {
	switch rule {
	case "min=NaN":
		type R struct {
			X float64 `json:"x" validate:"min=NaN"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	case "max=+Inf":
		type R struct {
			X float64 `json:"x" validate:"max=+Inf"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	case "gt=-Inf":
		type R struct {
			X float64 `json:"x" validate:"gt=-Inf"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	case "gte=NaN":
		type R struct {
			X float64 `json:"x" validate:"gte=NaN"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	case "lt=+Inf":
		type R struct {
			X float64 `json:"x" validate:"lt=+Inf"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	case "lte=-Inf":
		type R struct {
			X float64 `json:"x" validate:"lte=-Inf"`
		}
		httpx.Post(s, "/r", func(context.Context, R) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
	}
	return s.Build()
}

func TestNativeRoutingAndDefaults(t *testing.T) {
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	type OrderReq struct {
		ID string `path:"id"`
	}
	httpx.Get(s, "/{$}", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"page": "home"}, nil
	}, httpx.Public())
	httpx.Get(s, "/v1/orders/{id}", func(_ context.Context, r OrderReq) (map[string]string, error) {
		return map[string]string{"id": r.ID}, nil
	}, httpx.Public())
	httpx.Post(s, "/v1/orders/export", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"action": "export"}, nil
	}, httpx.Public())
	s.Raw(http.MethodGet, "/files/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	}), httpx.Public())
	g := s.Group("/api", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Group", "1")
			next.ServeHTTP(w, r)
		})
	})
	httpx.Get(g, "/ping", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"pong": "1"}, nil
	}, httpx.Public())

	// Root exact match GET /{$}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "home") {
		t.Fatalf("GET / failed: %d %s", rec.Code, rec.Body.String())
	}

	// GET /v1/orders/42 and POST /v1/orders/export coexist.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/orders/42", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"42"`) {
		t.Fatalf("GET /v1/orders/42 failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/orders/export", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "export") {
		t.Fatalf("POST /v1/orders/export failed: %d %s", rec.Code, rec.Body.String())
	}

	// Trailing-slash subtree match.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/files/a/b.txt", nil))
	if rec.Code != 200 || rec.Body.String() != "/files/a/b.txt" {
		t.Fatalf("GET /files/a/b.txt failed: %d %s", rec.Code, rec.Body.String())
	}

	// Structured JSON 404 & default /docs is 404.
	for _, p := range []string{"/missing", "/docs", "/docs/openapi.json"} {
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != 404 || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s expected JSON 404, got %d ct=%s body=%s", p, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}

	// Structured JSON 405 with Allow including HEAD.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/orders/42", nil))
	if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "HEAD") || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Fatalf("expected 405 with HEAD/GET Allow, got %d allow=%q body=%s", rec.Code, rec.Header().Get("Allow"), rec.Body.String())
	}

	// Group routing with middleware and OPTIONS allowed.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ping", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Group") != "1" {
		t.Fatalf("GET /api/ping failed: %d x-group=%q", rec.Code, rec.Header().Get("X-Group"))
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/api/ping", nil))
	if rec.Code != http.StatusNoContent || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Fatalf("OPTIONS /api/ping failed: %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	// Default /healthz returns {"status":"ok"}.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("/healthz unexpected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestJSONSecurityGuards(t *testing.T) {
	type Req struct {
		SKU string `json:"sku" validate:"required"`
	}
	s, err := httpx.New(httpx.WithMaxBodyBytes(32))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/sku", func(context.Context, Req) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())

	// Missing/non-JSON Content-Type CSRF guard -> 415.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/sku", strings.NewReader(`{"sku":"a"}`))
	req.Header.Set("Content-Type", "text/plain")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Unknown field rejected.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/sku", strings.NewReader(`{"sku":"a","x":1}`))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Trailing garbage rejected.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/sku", strings.NewReader(`{"sku":"a"}{"b":2}`))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for trailing garbage, got %d body=%s", rec.Code, rec.Body.String())
	}

	// MaxBytesError -> 413.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/sku", strings.NewReader(`{"sku":"`+strings.Repeat("x", 64)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthGateRawPrincipalAndPipeline(t *testing.T) {
	var logBuf syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	var seenPattern, seenSub string
	verifier := stubVerifier{fn: func(_ context.Context, r *http.Request) (contract.Principal, error) {
		if c, err := r.Cookie("session"); err == nil && c.Value == "ok" {
			return contract.Principal{
				Subject: "alice",
				Tenant:  "t1",
				Perms:   map[string]struct{}{"files:read": {}},
			}, nil
		}
		if r.Header.Get("X-Fail") == "infra" {
			return contract.Principal{}, fmt.Errorf("db timeout: %w", errors.New("connection refused"))
		}
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "UNAUTH", "missing cookie")
	}}

	s, err := httpx.New(
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(verifier),
		httpx.WithMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Simulate buggy pre-auth middleware injecting a principal on public route.
				if r.Header.Get("X-Spoof") == "1" {
					r = r.WithContext(contract.ContextWithPrincipal(r.Context(), contract.Principal{Subject: "spoofed"}))
				}
				next.ServeHTTP(w, r)
			})
		}),
		httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seenPattern = httpx.RoutePattern(r.Context())
				if p, ok := contract.PrincipalFromContext(r.Context()); ok {
					seenSub = p.Subject
				}
				next.ServeHTTP(w, r)
			})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	s.Raw(http.MethodGet, "/files/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := contract.PrincipalFromContext(r.Context())
		if !ok {
			t.Error("expected Principal in Raw handler")
		}
		_, _ = fmt.Fprintf(w, "%s:%s", p.Subject, p.Tenant)
	}), httpx.RequirePerm("files:read"))

	s.Raw(http.MethodPost, "/admin", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), httpx.RequirePerm("secret:admin"))

	s.Raw(http.MethodGet, "/public", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := contract.PrincipalFromContext(r.Context())
		if ok || p.Subject != "" {
			t.Errorf("expected cleared principal on Public route, got %+v ok=%v", p, ok)
		}
		_, _ = io.WriteString(w, p.Subject)
	}), httpx.Public())

	// Cookie auth success on Raw endpoint.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/files/99", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
	s.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "alice:t1" {
		t.Fatalf("expected alice:t1, got %d %q", rec.Code, rec.Body.String())
	}
	if seenPattern != "/files/{id}" || seenSub != "alice" {
		t.Fatalf("post-auth saw pattern=%q sub=%q", seenPattern, seenSub)
	}

	// 403 must not leak internal perm name to client, and AccessLog records principal.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
	s.ServeHTTP(rec, req)
	if rec.Code != 403 || strings.Contains(rec.Body.String(), "secret:admin") {
		t.Fatalf("403 leaked perm or wrong code: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), `"principal":"alice"`) || !strings.Contains(logBuf.String(), `"status":403`) {
		t.Fatalf("403 access log missing principal alice: %s", logBuf.String())
	}

	// 401 infra error logs cause_chain.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/files/1", nil)
	req.Header.Set("X-Fail", "infra")
	s.ServeHTTP(rec, req)
	if rec.Code != 401 || !strings.Contains(logBuf.String(), "connection refused") {
		t.Fatalf("expected 401 + cause_chain log, got %d logs=%s", rec.Code, logBuf.String())
	}

	// Public route shadows spoofed pre-auth principal.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/public", nil)
	req.Header.Set("X-Spoof", "1")
	s.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "" {
		t.Fatalf("expected spoofed principal shadowed, got %q", rec.Body.String())
	}
}

func TestRecoverPanicAnd101Committed(t *testing.T) {
	var logBuf syncBuffer
	s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewJSONHandler(&logBuf, nil))))
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(http.MethodGet, "/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}), httpx.Public())
	s.Raw(http.MethodGet, "/abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}), httpx.Public())
	s.Raw(http.MethodGet, "/upgrade", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols)
		panic("after-101")
	}), httpx.Public())

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))
	reqID := rec.Header().Get("X-Request-Id")
	if rec.Code != 500 || reqID == "" || !strings.Contains(rec.Body.String(), reqID) {
		t.Fatalf("panic resp mismatch: %d reqID=%q body=%s", rec.Code, reqID, rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), `"status":500`) {
		t.Fatalf("access log missing 500: %s", logBuf.String())
	}

	// http.ErrAbortHandler re-panics unchanged.
	var rePanicked any
	func() {
		defer func() { rePanicked = recover() }()
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
	if rePanicked != http.ErrAbortHandler {
		t.Fatalf("expected ErrAbortHandler, got %v", rePanicked)
	}

	// 101 Switching Protocols counts as committed, so Recover must not write 500 JSON.
	rec101 := httptest.NewRecorder()
	s.ServeHTTP(rec101, httptest.NewRequest(http.MethodGet, "/upgrade", nil))
	if rec101.Code != http.StatusSwitchingProtocols || rec101.Body.Len() != 0 {
		t.Fatalf("101 should stay committed with empty body, got %d body=%q", rec101.Code, rec101.Body.String())
	}
}

func TestStreamingAndMultipart(t *testing.T) {
	s, err := httpx.New(httpx.WithMaxBodyBytes(1 << 20))
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(http.MethodGet, "/flush", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "chunk1")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush error: %v", err)
		}
		_, _ = io.WriteString(w, "chunk2")
	}), httpx.Public())
	s.Raw(http.MethodGet, "/stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = httpx.Stream(w, http.StatusOK, "text/event-stream", func(out io.Writer, flush func() error) error {
			if _, err := io.WriteString(out, "data: hi\n\n"); err != nil {
				return err
			}
			return flush()
		})
	}), httpx.Public())
	s.Raw(http.MethodPost, "/upload", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form, err := httpx.BindMultipart(r, 1<<16)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer func() { _ = form.RemoveAll() }()
		files := form.File["file"]
		if len(files) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, files[0].Filename)
	}), httpx.Public())

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/flush", nil))
	if rec.Code != 200 || rec.Body.String() != "chunk1chunk2" {
		t.Fatalf("flush failed: %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if rec.Code != 200 || rec.Body.String() != "data: hi\n\n" || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream failed: %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	fw, _ := mw.CreateFormFile("file", "hello.txt")
	_, _ = io.WriteString(fw, "payload")
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/upload", &mb)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "hello.txt" {
		t.Fatalf("upload failed: %d %q", rec.Code, rec.Body.String())
	}
}

func TestPluggableCodecs(t *testing.T) {
	s, err := httpx.New(
		httpx.WithResponseCodec(customEnvelopeCodec{}),
		httpx.WithErrorCodec(customErrorCodec{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(s, "/ok", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"v": "1"}, nil
	}, httpx.Public())
	httpx.Get(s, "/err", func(context.Context, httpx.Empty) (httpx.Empty, error) {
		return httpx.Empty{}, contract.NewError(contract.KindNotFound, "NOPE", "gone")
	}, httpx.Public())

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"code":200`) || !strings.Contains(rec.Body.String(), `"data":{"v":"1"}`) {
		t.Fatalf("custom response codec failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/err", nil))
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"err":"NOPE"`) {
		t.Fatalf("custom error codec failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTraceparentParser(t *testing.T) {
	valid := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tid, sid, ok := httpx.ParseTraceparent(valid)
	if !ok || tid != "4bf92f3577b34da6a3ce929d0e0e4736" || sid != "00f067aa0ba902b7" {
		t.Fatalf("valid failed: %q %q %v", tid, sid, ok)
	}
	invalid := []string{
		"",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", // all-zero trace-id
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01", // all-zero span-id
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", // version ff
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01", // uppercase hex
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-010",
		"00_4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	}
	for _, s := range invalid {
		if _, _, ok := httpx.ParseTraceparent(s); ok {
			t.Errorf("expected reject for %q", s)
		}
	}
	allocs := testing.AllocsPerRun(100, func() {
		_, _, _ = httpx.ParseTraceparent(valid)
	})
	if allocs != 0 {
		t.Fatalf("ParseTraceparent allocs=%v, want 0", allocs)
	}
}

func TestHostTransportLifecycle(t *testing.T) {
	s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithName("api"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name() != "api" || s.Role() != host.RoleEntry {
		t.Fatalf("unexpected identity: name=%q role=%v", s.Name(), s.Role())
	}
	ctx := context.Background()
	addr, err := s.Bind(ctx)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()

	resp, err := http.Get("http://" + addr.Addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("healthz status=%d", resp.StatusCode)
	}

	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.Drain(dctx); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
}

type failingRespCodec struct{}

func (failingRespCodec) Encode(http.ResponseWriter, *http.Request, int, any) error {
	return errors.New("encode boom")
}

func TestReviewRegressionSuite(t *testing.T) {
	t.Run("JSON cannot override path/query/header fields", func(t *testing.T) {
		type Req struct {
			ID  string `path:"id"`
			Key string `header:"X-Key"`
			SKU string `json:"sku"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/o/{id}", func(_ context.Context, r Req) (Req, error) { return r, nil }, httpx.Public())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/o/real", strings.NewReader(`{"id":"evil","sku":"ok"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Key", "k")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 overriding path field, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("duplicate and malformed routes fail Build without panic and ServeHTTP returns generic 500", func(t *testing.T) {
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		s.Raw(http.MethodGet, "/dup", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		s.Raw(http.MethodGet, "/dup", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		s.Raw(http.MethodGet, "/bad/{unclosed", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		if err := s.Build(); err == nil {
			t.Fatal("expected Build error")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dup", nil))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "service misconfigured") || strings.Contains(rec.Body.String(), "unclosed") {
			t.Fatalf("expected generic 500 JSON, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("handleErr logs 5xx and 499 at LogLevel", func(t *testing.T) {
		var buf syncBuffer
		s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/e500", func(context.Context, httpx.Empty) (httpx.Empty, error) {
			return httpx.Empty{}, contract.NewError(contract.KindInternal, "DB_ERR", "secret").WithCause(errors.New("root-cause"))
		}, httpx.Public())
		httpx.Get(s, "/e499", func(context.Context, httpx.Empty) (httpx.Empty, error) {
			return httpx.Empty{}, context.Canceled
		}, httpx.Public())
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/e500", nil))
		if rec.Code != 500 || !strings.Contains(buf.String(), "root-cause") {
			t.Fatalf("500 log missing cause: %d logs=%s", rec.Code, buf.String())
		}
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/e499", nil))
		if rec.Code != 499 || !strings.Contains(buf.String(), `"level":"INFO"`) {
			t.Fatalf("499 log expected INFO: %d logs=%s", rec.Code, buf.String())
		}
	})

	t.Run("WithTimeout and per-endpoint Timeout enforce context deadline", func(t *testing.T) {
		s, err := httpx.New(httpx.WithTimeout(50 * time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/slow", func(ctx context.Context, _ httpx.Empty) (httpx.Empty, error) {
			_, ok := ctx.Deadline()
			if !ok {
				t.Error("expected deadline on ctx")
			}
			return httpx.Empty{}, nil
		}, httpx.Public(), httpx.Timeout(20*time.Millisecond))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/slow", nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status=%d", rec.Code)
		}
	})

	t.Run("Endpoints exposes FieldMeta and ErrorSpecs; docs mounts /docs and /docs/", func(t *testing.T) {
		type Req struct {
			ID string `path:"id" validate:"required"`
		}
		docs := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "docs:"+r.URL.Path)
		})
		s, err := httpx.New(httpx.WithDocsEnabled(true), httpx.WithDocsHandler(docs))
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/items/{id}", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil },
			httpx.Public(), httpx.Errors(contract.ErrorSpec{Status: 404, Code: "NOT_FOUND"}))
		eps := s.Endpoints()
		if len(eps) != 1 || len(eps[0].Fields) != 1 || len(eps[0].ErrorSpecs) != 1 || eps[0].ErrorSpecs[0].Code != "NOT_FOUND" {
			t.Fatalf("unexpected Endpoints: %+v", eps)
		}
		for _, p := range []string{"/docs", "/docs/openapi.json"} {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
			if rec.Code != 200 || rec.Body.String() != "docs:"+p {
				t.Fatalf("%s failed: %d %q", p, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("401 cause_chain walks contract.Error cause", func(t *testing.T) {
		var buf syncBuffer
		v := stubVerifier{fn: func(context.Context, *http.Request) (contract.Principal, error) {
			return contract.Principal{}, contract.NewError(contract.KindUnavailable, "AUTH_DOWN", "down").WithCause(errors.New("redis-down"))
		}}
		s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))), httpx.WithAuthVerifier(v))
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/p", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.RequireAuth())
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))
		if rec.Code != 401 || !strings.Contains(buf.String(), "redis-down") {
			t.Fatalf("expected 401 with redis-down cause_chain: %d logs=%s", rec.Code, buf.String())
		}
	})

	t.Run("respCodec Encode failure returns 500 JSON when uncommitted", func(t *testing.T) {
		s, err := httpx.New(httpx.WithResponseCodec(failingRespCodec{}))
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/enc", func(context.Context, httpx.Empty) (map[string]string, error) { return map[string]string{"a": "b"}, nil }, httpx.Public())
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/enc", nil))
		if rec.Code != 500 || !strings.Contains(rec.Body.String(), "internal server error") {
			t.Fatalf("expected 500 JSON on encode failure: %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("pre/post dive, dive required, omitempty, nested struct, NaN query", func(t *testing.T) {
		type Meta struct {
			Owner string `json:"owner" validate:"required"`
		}
		type Req struct {
			Tags  []string `json:"tags" validate:"min=1,dive,required,min=2"`
			Email string   `json:"email" validate:"omitempty,email"`
			Meta  Meta     `json:"meta"`
			Score float64  `query:"score" validate:"min=0"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/nest", func(context.Context, Req) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/nest?score=NaN", strings.NewReader(`{"tags":["","a"],"email":"","meta":{"owner":""}}`))
		req.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d body=%s", rec.Code, body)
		}
		for _, want := range []string{"tags[0]", "tags[1]", "meta.owner", "score"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in %s", want, body)
			}
		}
		if strings.Contains(body, `"email"`) {
			t.Errorf("omitempty,email should allow empty string: %s", body)
		}
	})

	t.Run("Group nil middleware fails Build and Allow deduplicates HEAD", func(t *testing.T) {
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Group("/g", nil)
		if err := s.Build(); err == nil {
			t.Fatal("expected Build error for nil group middleware")
		}

		s2, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		s2.Raw(http.MethodGet, "/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		s2.Raw(http.MethodHead, "/r", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
		rec := httptest.NewRecorder()
		s2.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/r", nil))
		if allow := rec.Header().Get("Allow"); rec.Code != 405 || strings.Count(allow, "HEAD") != 1 {
			t.Fatalf("expected single HEAD in Allow, got %d allow=%q", rec.Code, allow)
		}
	})

	t.Run("BindMultipart wrong Content-Type and 413 MaxBytesError", func(t *testing.T) {
		s, err := httpx.New(httpx.WithMaxBodyBytes(16))
		if err != nil {
			t.Fatal(err)
		}
		s.Raw(http.MethodPost, "/up", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := httpx.BindMultipart(r, 1024); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				var u interface{ Unwrap() error }
				if errors.As(err, &u) {
					_, _ = io.WriteString(w, u.Unwrap().Error())
				}
			}
		}), httpx.Public())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/up", strings.NewReader("plain"))
		req.Header.Set("Content-Type", "text/plain")
		s.ServeHTTP(rec, req)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "INVALID_MULTIPART") {
			t.Fatalf("wrong ct: %d %s", rec.Code, rec.Body.String())
		}
		var mb bytes.Buffer
		mw := multipart.NewWriter(&mb)
		fw, _ := mw.CreateFormFile("f", "big.txt")
		_, _ = io.WriteString(fw, strings.Repeat("x", 128))
		_ = mw.Close()
		req = httptest.NewRequest(http.MethodPost, "/up", &mb)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), "PAYLOAD_TOO_LARGE") {
			t.Fatalf("expected PAYLOAD_TOO_LARGE, got %d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRecursiveStructsAndUnicodeCaseFold(t *testing.T) {
	t.Run("self-referential, mutual recursion, and diamond structs", func(t *testing.T) {
		type Node struct {
			Name string `json:"name" validate:"required"`
			Next *Node  `json:"next"`
		}
		type B struct {
			Code string `json:"code" validate:"required"`
			A    *struct {
				Title string `json:"title" validate:"required"`
				B     *B     `json:"b"`
			} `json:"a"`
		}
		type Addr struct {
			City string `json:"city" validate:"required"`
		}
		type Diamond struct {
			Left  Addr `json:"left"`
			Right Addr `json:"right"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/node", func(context.Context, Node) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Post(s, "/mutual", func(context.Context, B) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		httpx.Post(s, "/diamond", func(context.Context, Diamond) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		if err := s.Build(); err != nil {
			t.Fatalf("Build failed on recursive structs: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/diamond", strings.NewReader(`{"left":{"city":""},"right":{"city":""}}`))
		req.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != 422 || !strings.Contains(body, "left.city") || !strings.Contains(body, "right.city") {
			t.Fatalf("expected both diamond branches validated, got %d body=%s", rec.Code, body)
		}
	})

	t.Run("Unicode Kelvin sign case-folding cannot overwrite query field", func(t *testing.T) {
		type Req struct {
			Key string `query:"key"`
			SKU string `json:"sku"`
		}
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Post(s, "/fold", func(_ context.Context, r Req) (Req, error) { return r, nil }, httpx.Public())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/fold", strings.NewReader("{\"\u212Aey\":\"spoof\",\"sku\":\"a\"}"))
		req.Header.Set("Content-Type", "application/json")
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_JSON") {
			t.Fatalf("expected 400 INVALID_JSON on Kelvin-sign key, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestServeHTTPLogsBuildFailureOnce(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	s, err := httpx.New(httpx.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Raw(http.MethodGet, "/dup", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
	s.Raw(http.MethodGet, "/dup", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())
	if err := s.Build(); err == nil {
		t.Fatal("expected build error")
	}
	if buf.Len() != 0 {
		t.Fatalf("Build() must not log directly, got %s", buf.String())
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dup", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "SERVICE_MISCONFIGURED") {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
	if n := strings.Count(buf.String(), "httpx build failed"); n != 1 {
		t.Fatalf("expected ServeHTTP to log build failure once, got %d: %s", n, buf.String())
	}
}

func TestRawTimeoutWithSuccessStatus(t *testing.T) {
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	var hasDeadline bool
	var remaining time.Duration
	s.Raw(http.MethodGet, "/raw-timeout", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dl, ok := r.Context().Deadline()
		hasDeadline = ok
		if ok {
			remaining = time.Until(dl)
		}
		w.WriteHeader(http.StatusAccepted)
	}), httpx.Public(), httpx.SuccessStatus(http.StatusAccepted), httpx.Timeout(100*time.Millisecond))

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw-timeout", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}
	if !hasDeadline || remaining <= 0 || remaining > time.Second {
		t.Fatalf("expected raw route context deadline ~100ms, got hasDeadline=%v remaining=%v", hasDeadline, remaining)
	}
}

func TestEndpointMetaAndAuthSchemes(t *testing.T) {
	type CreateReq struct {
		Name string `json:"name"`
	}
	type CreateResp struct {
		ID string `json:"id"`
	}
	bearer := contract.AuthScheme{Name: "bearerAuth", Type: "http", Scheme: "bearer", Description: "JWT"}
	apiKey := contract.AuthScheme{Name: "keyAuth", Type: "apiKey", In: "header", HeaderName: "X-API-Key"}
	verifier := stubVerifier{fn: func(_ context.Context, _ *http.Request) (contract.Principal, error) {
		return contract.Principal{Subject: "u1"}, nil
	}}
	s, err := httpx.New(
		httpx.WithAuthScheme(bearer, verifier),
		httpx.WithAuthScheme(apiKey, verifier),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Failed duplicate registration must not pollute AuthSchemes().
	if _, err := httpx.New(httpx.WithAuthScheme(bearer, verifier), httpx.WithAuthScheme(bearer, verifier)); err == nil {
		t.Fatal("expected duplicate auth scheme error")
	}
	// Cloned slice mutation must not affect server state.
	gotSchemes := s.AuthSchemes()
	if len(gotSchemes) != 2 || gotSchemes[0] != bearer || gotSchemes[1] != apiKey {
		t.Fatalf("AuthSchemes() = %+v", gotSchemes)
	}
	gotSchemes[0].Name = "mutated"
	if s.AuthSchemes()[0].Name != "bearerAuth" {
		t.Fatalf("AuthSchemes() did not return cloned slice: %+v", s.AuthSchemes())
	}

	httpx.Post(s, "/items", func(_ context.Context, _ CreateReq) (CreateResp, error) {
		return CreateResp{ID: "1"}, nil
	}, httpx.RequireAuth(), httpx.UseAuthScheme("bearerAuth"), httpx.SuccessStatus(http.StatusCreated))
	httpx.Delete(s, "/items/{id}", func(_ context.Context, _ httpx.Empty) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	s.Raw(http.MethodGet, "/raw", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), httpx.Public())

	eps := s.Endpoints()
	if len(eps) != 3 {
		t.Fatalf("len(Endpoints) = %d, want 3", len(eps))
	}
	if eps[0].SuccessStatus != http.StatusCreated || eps[0].ReqType != reflect.TypeFor[CreateReq]() || eps[0].RespType != reflect.TypeFor[CreateResp]() {
		t.Fatalf("POST meta mismatch: %+v", eps[0])
	}
	if eps[1].SuccessStatus != http.StatusNoContent || eps[1].ReqType != reflect.TypeFor[httpx.Empty]() || eps[1].RespType != reflect.TypeFor[httpx.Empty]() {
		t.Fatalf("DELETE meta mismatch: %+v", eps[1])
	}
	if eps[2].SuccessStatus != 0 || eps[2].ReqType != nil || eps[2].RespType != nil {
		t.Fatalf("Raw meta mismatch: %+v", eps[2])
	}
}

func TestPatchAndNestedGroupAndGroupRaw(t *testing.T) {
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	api := s.Group("/api")
	v1 := api.Group("/v1")
	type patchResp struct {
		OK bool `json:"ok"`
	}
	httpx.Patch(v1, "/items", func(context.Context, httpx.Empty) (patchResp, error) {
		return patchResp{OK: true}, nil
	}, httpx.Public())
	v1.Raw(http.MethodGet, "/raw", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}), httpx.Public())
	if err := s.Build(); err != nil {
		t.Fatalf("build: %v", err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/items", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body.String())
	}
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/raw", nil))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("Group.Raw = %d, want 202", rec2.Code)
	}
}
