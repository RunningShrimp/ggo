package httpx_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestWithTLSConfigRejectsLegacyVersions(t *testing.T) {
	if _, err := httpx.New(httpx.WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS10})); err == nil {
		t.Fatal("expected error for TLS 1.0")
	}
	if _, err := httpx.New(httpx.WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS11})); err == nil {
		t.Fatal("expected error for TLS 1.1")
	}
	if _, err := httpx.New(httpx.WithTLSConfig(&tls.Config{})); err != nil {
		t.Fatalf("expected TLS default to succeed: %v", err)
	}
}

func TestEndpointInvokerMaxBodyBytesAndNoURLConfusion(t *testing.T) {
	s, err := httpx.New(httpx.WithMaxBodyBytes(16))
	if err != nil {
		t.Fatal(err)
	}
	type itemReq struct {
		A    string `path:"a"`
		B    string `path:"b"`
		Body string `json:"body"`
	}
	httpx.Post(s, "/items/{a}/{b}", func(_ context.Context, r itemReq) (string, error) {
		return r.A + ":" + r.B, nil
	}, httpx.Public(), httpx.WithExposeMCPTool("item_post", "post item"), httpx.MaxBodyBytes(20))
	type bulkReq struct {
		Body string `json:"body"`
	}
	httpx.Post(s, "/items/x/bulk", func(_ context.Context, _ bulkReq) (string, error) {
		return "bulk", nil
	}, httpx.Public(), httpx.MaxBodyBytes(1024))
	inv, ok := s.EndpointInvoker("POST", "/items/{a}/{b}")
	if !ok {
		t.Fatal("missing invoker")
	}
	// Attempting to collide with /items/x/bulk must NOT raise MaxBodyBytes to 1024.
	_, err = inv(t.Context(), &spi.CallMeta{Metadata: map[string]string{":path.a": "x", ":path.b": "bulk"}}, []byte(`{"body":"`+strings.Repeat("a", 50)+`"}`))
	if err == nil {
		t.Fatal("expected 413 for oversized payload despite route collision")
	}
	// "//evil.com" must not confuse URL host parsing.
	out, err := inv(t.Context(), &spi.CallMeta{Metadata: map[string]string{":path.a": "", ":path.b": "evil.com"}}, []byte(`{}`))
	if err != nil || !strings.Contains(string(out.(json.RawMessage)), ":evil.com") {
		t.Fatalf("unexpected result: %v %v", out, err)
	}
}

func TestBindDefinedSliceAndValidationHardening(t *testing.T) {
	type Tags []string
	type badSliceReq struct {
		T Tags `query:"t"`
	}
	s, _ := httpx.New()
	httpx.Get(s, "/tags", func(_ context.Context, _ badSliceReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	if err := s.Build(); err == nil {
		t.Fatal("expected compile error for defined slice type Tags")
	}

	type collisionReq struct {
		PathID string `path:"id"`
		BodyID string `json:"id"`
	}
	s2, _ := httpx.New()
	httpx.Post(s2, "/c/{id}", func(_ context.Context, _ collisionReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	if err := s2.Build(); err == nil {
		t.Fatal("expected compile error for path/json name collision")
	}

	type emailReq struct {
		Email string `json:"email" validate:"email"`
		Big   int64  `json:"big" validate:"gt=9007199254740992"`
	}
	s3, _ := httpx.New()
	httpx.Post(s3, "/e", func(_ context.Context, _ emailReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/e", strings.NewReader(`{"email":"a@.","big":9007199254740993}`))
	req.Header.Set("Content-Type", "application/json")
	s3.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid email a@., got %d %s", w.Code, w.Body)
	}
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/e", strings.NewReader(`{"email":"ok@example.com","big":9007199254740992}`))
	req2.Header.Set("Content-Type", "application/json")
	s3.ServeHTTP(w2, req2)
	if w2.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for big == threshold, got %d %s", w2.Code, w2.Body)
	}
	w3 := httptest.NewRecorder()
	req3 := httptest.NewRequest("POST", "/e", strings.NewReader(`{"email":"ok@example.com","big":9007199254740993}`))
	req3.Header.Set("Content-Type", "application/json")
	s3.ServeHTTP(w3, req3)
	if w3.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for valid email and int64 > 2^53, got %d %s", w3.Code, w3.Body)
	}
}

func TestGroupMountAndSSERetryValidation(t *testing.T) {
	s, _ := httpx.New()
	s.Group("GET /api").Mount("/v1/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	}), httpx.Public())
	if err := s.Build(); err == nil {
		t.Fatal("expected build error for Group.Mount method injection")
	}

	src := make(chan httpx.SSEEvent, 1)
	src <- httpx.SSEEvent{Data: "x", Retry: 500 * time.Microsecond}
	close(src)
	rec := httptest.NewRecorder()
	if err := httpx.WriteSSE(t.Context(), rec, src); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), "retry: 1\n") {
		t.Fatalf("expected sub-ms retry rounded to 1, got %q", rec.Body.String())
	}

	bad := make(chan httpx.SSEEvent, 1)
	bad <- httpx.SSEEvent{Data: "x", Retry: -time.Second}
	close(bad)
	if err := httpx.WriteSSE(t.Context(), httptest.NewRecorder(), bad); err == nil {
		t.Fatal("expected error for negative SSE retry")
	}

	sPub, _ := httpx.New()
	var gotTenant string
	httpx.Get(sPub, "/pub", func(ctx context.Context, _ httpx.Empty) (httpx.Empty, error) {
		gotTenant = contract.TenantFromContext(ctx)
		return httpx.Empty{}, nil
	}, httpx.Public())
	r := httptest.NewRequest("GET", "/pub", nil)
	r = r.WithContext(contract.ContextWithTenant(r.Context(), "stale-tenant"))
	sPub.ServeHTTP(httptest.NewRecorder(), r)
	if gotTenant != "" {
		t.Fatalf("PolicyPublic leaked tenant %q", gotTenant)
	}
}
