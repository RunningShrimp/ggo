package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/auth"
)

func TestAPIKeyVerifierIdentityRotationAndNoKeyEcho(t *testing.T) {
	shortSecret := "short-secret"
	if _, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{Key: shortSecret, Subject: "svc"})); err == nil || strings.Contains(err.Error(), shortSecret) {
		t.Fatalf("expected error without echoing raw key, got: %v", err)
	}

	key1 := "first-valid-api-key-123456"
	key2 := "second-valid-api-key-789012"
	v, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{
		Key:     key1,
		Subject: "billing-svc",
		Tenant:  "t1",
		Roles:   []string{"service"},
		Perms:   []string{"order:read"},
	}))
	if err != nil {
		t.Fatalf("NewAPIKeyVerifier failed: %v", err)
	}
	var _ contract.AuthVerifier = v
	if p, err := v.Authenticate(t.Context(), contract.Credentials{Scheme: "apiKey", Token: key1}); err != nil || p.Subject != "billing-svc" {
		t.Fatalf("raw key: %v %v", p, err)
	}
	if _, err := v.Authenticate(t.Context(), contract.Credentials{Scheme: "bearer", Token: key1}); err == nil {
		t.Fatal("bearer used as API key")
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-API-Key", key1)
	p, err := v.Verify(context.Background(), req)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if p.Subject != "billing-svc" || p.Tenant != "t1" || !p.HasRole("service") || !p.HasPerm("order:read") {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Wrong key error must never echo presented key.
	badKey := "wrong-presented-secret-key"
	badReq := httptest.NewRequest("GET", "/", nil)
	badReq.Header.Set("X-API-Key", badKey)
	if _, err := v.Verify(context.Background(), badReq); err == nil || strings.Contains(err.Error(), badKey) {
		t.Fatalf("expected unauthenticated error without raw key echo, got: %v", err)
	}

	// Atomic rotation replaces key1 with key2.
	if err := v.Rotate(auth.WithKey(auth.APIKeyEntry{Key: key2, Subject: "order-svc", Tenant: "t2"})); err != nil {
		t.Fatalf("Rotate failed: %v", err)
	}
	if _, err := v.Verify(context.Background(), req); err == nil {
		t.Fatal("expected rotated-out key1 to fail")
	}
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.Header.Set("X-API-Key", key2)
	p2, err := v.Verify(context.Background(), req2)
	if err != nil || p2.Subject != "order-svc" || p2.Tenant != "t2" {
		t.Fatalf("rotated key2 verify failed: p=%+v err=%v", p2, err)
	}

	// RBAC helpers.
	handler := auth.RequirePerm("order:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	w401 := httptest.NewRecorder()
	handler.ServeHTTP(w401, httptest.NewRequest("GET", "/", nil))
	if w401.Code != http.StatusUnauthorized {
		t.Fatalf("no principal status = %d, want 401", w401.Code)
	}
	r403 := httptest.NewRequest("GET", "/", nil)
	r403 = r403.WithContext(contract.ContextWithPrincipal(r403.Context(), p2))
	w403 := httptest.NewRecorder()
	handler.ServeHTTP(w403, r403)
	if w403.Code != http.StatusForbidden {
		t.Fatalf("missing perm status = %d, want 403", w403.Code)
	}
	r200 := httptest.NewRequest("GET", "/", nil)
	r200 = r200.WithContext(contract.ContextWithPrincipal(r200.Context(), p))
	w200 := httptest.NewRecorder()
	handler.ServeHTTP(w200, r200)
	if w200.Code != http.StatusOK {
		t.Fatalf("valid perm status = %d, want 200", w200.Code)
	}
}

func TestRequireRoleMiddleware(t *testing.T) {
	h := auth.RequireRole("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	w401 := httptest.NewRecorder()
	h.ServeHTTP(w401, httptest.NewRequest(http.MethodGet, "/", nil))
	if w401.Code != http.StatusUnauthorized {
		t.Fatalf("anon status = %d, want 401", w401.Code)
	}
	r403 := httptest.NewRequest(http.MethodGet, "/", nil)
	r403 = r403.WithContext(contract.ContextWithPrincipal(r403.Context(), contract.Principal{Subject: "u1", Roles: []string{"viewer"}}))
	w403 := httptest.NewRecorder()
	h.ServeHTTP(w403, r403)
	if w403.Code != http.StatusForbidden {
		t.Fatalf("wrong role status = %d, want 403", w403.Code)
	}
	r200 := httptest.NewRequest(http.MethodGet, "/", nil)
	r200 = r200.WithContext(contract.ContextWithPrincipal(r200.Context(), contract.Principal{Subject: "u2", Roles: []string{"admin"}}))
	w200 := httptest.NewRecorder()
	h.ServeHTTP(w200, r200)
	if w200.Code != http.StatusOK {
		t.Fatalf("admin role status = %d, want 200", w200.Code)
	}
}

func TestAPIKeyReviewFixes(t *testing.T) {
	if v, err := auth.NewAPIKeyVerifier(); v != nil || err == nil {
		t.Fatalf("expected (nil, err), got (%v, %v)", v, err)
	}
	if _, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{Key: "valid-long-key-123456", Subject: "   "})); err == nil {
		t.Fatal("expected empty subject to fail")
	}
	if ce, ok := errors.AsType[*contract.Error](auth.ErrUnauthenticated); !ok || ce.Kind() != contract.KindUnauthenticated {
		t.Fatalf("ErrUnauthenticated = %T (%v), want *contract.Error KindUnauthenticated", auth.ErrUnauthenticated, auth.ErrUnauthenticated)
	}
	rawKey := "padded-valid-api-key-123456"
	v, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{Key: "  " + rawKey + "  ", Subject: "  svc  "}))
	if err != nil {
		t.Fatal(err)
	}
	// Missing key returns wrapped ErrUnauthenticated.
	if _, err := v.Verify(t.Context(), httptest.NewRequest("GET", "/", nil)); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("missing key err = %v, want ErrUnauthenticated", err)
	}
	// HTTP Authorization: ApiKey <token> succeeds even with Authorization metadata set.
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "ApiKey "+rawKey)
	p, err := v.Verify(t.Context(), req)
	if err != nil || p.Subject != "svc" {
		t.Fatalf("Authorization ApiKey failed: %+v %v", p, err)
	}
	// Mismatched Authorization header fails even if Scheme is apiKey.
	if _, err := v.Authenticate(t.Context(), contract.Credentials{
		Scheme:   "apiKey",
		Token:    rawKey,
		Metadata: map[string][]string{"authorization": {"Bearer other"}},
	}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("mismatched auth header err = %v", err)
	}
}
