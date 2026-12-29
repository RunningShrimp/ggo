package httpx_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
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
		PathID string `path:"id" json:"-"`
		BodyID string `json:"id"`
	}
	s2, _ := httpx.New()
	httpx.Post(s2, "/c/{id}", func(_ context.Context, _ collisionReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	if err := s2.Build(); err == nil || !strings.Contains(err.Error(), "conflicts with path/query/header field") {
		t.Fatalf("expected compile error for path/json name collision, got %v", err)
	}

	type mixedNoDashReq struct {
		PathID string `path:"id"`
		SKU    string `json:"sku"`
	}
	sMixed, _ := httpx.New()
	httpx.Post(sMixed, "/m/{id}", func(_ context.Context, _ mixedNoDashReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	if err := sMixed.Build(); err == nil || !strings.Contains(err.Error(), `field PathID: mixes path/query/header with JSON body; add json:"-" tag`) {
		t.Fatalf("expected mixed struct json:\"-\" error, got %v", err)
	}

	type pureQueryReq struct {
		Q    string  `query:"q"`
		Bare *string `query:"bare"`
		Skip string  `query:"skip"`
		Enc  string  `query:"k 1"`
		Dup  string  `query:"dup"`
		Miss string  `query:"miss" default:"d"`
	}
	sPure, _ := httpx.New()
	httpx.Get(sPure, "/pure", func(_ context.Context, r pureQueryReq) (pureQueryReq, error) {
		return r, nil
	}, httpx.Public())
	if err := sPure.Build(); err != nil {
		t.Fatalf("pure query struct without json:\"-\" should build: %v", err)
	}
	wp := httptest.NewRecorder()
	sPure.ServeHTTP(wp, httptest.NewRequest("GET", "/pure?q=hello+world%21&bare&skip=bad;1&k%201=v%3B1&dup=first&dup=second&bad=%zz", nil))
	if wp.Code != http.StatusOK ||
		!strings.Contains(wp.Body.String(), `"Q":"hello world!"`) ||
		!strings.Contains(wp.Body.String(), `"Bare":""`) ||
		!strings.Contains(wp.Body.String(), `"Skip":""`) ||
		!strings.Contains(wp.Body.String(), `"Enc":"v;1"`) ||
		!strings.Contains(wp.Body.String(), `"Dup":"first"`) ||
		!strings.Contains(wp.Body.String(), `"Miss":"d"`) {
		t.Fatalf("unexpected queryParam binding: %d %s", wp.Code, wp.Body)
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

type ctxCheckErrCodec struct{ sawDeadline *bool }

func (c ctxCheckErrCodec) EncodeError(w http.ResponseWriter, r *http.Request, _ *contract.Error, status int, _, _ string) error {
	_, *c.sawDeadline = r.Context().Deadline()
	w.WriteHeader(status)
	return nil
}

func TestErrorPathsReceiveTimeoutContext(t *testing.T) {
	var saw bool
	s, err := httpx.New(httpx.WithErrorCodec(ctxCheckErrCodec{&saw}), httpx.WithTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	type Req struct {
		N int `query:"n" validate:"min=1"`
	}
	httpx.Get(s, "/bind-err", func(context.Context, Req) (map[string]string, error) {
		return nil, nil
	}, httpx.Public())
	httpx.Get(s, "/fn-err", func(context.Context, httpx.Empty) (map[string]string, error) {
		return nil, contract.NewError(contract.KindNotFound, "MISSING", "gone")
	}, httpx.Public())
	httpx.Get(s, "/enc-err", func(context.Context, httpx.Empty) (chan int, error) {
		return make(chan int), nil
	}, httpx.Public())
	for _, path := range []string{"/bind-err?n=0", "/fn-err", "/enc-err"} {
		saw = false
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		if !saw {
			t.Errorf("%s: ErrorCodec did not receive endpoint timeout context", path)
		}
	}
}
