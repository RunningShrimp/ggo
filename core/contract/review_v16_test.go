package contract_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

func TestTenantIsolationAndNilSafety(t *testing.T) {
	ctx := contract.ContextWithTenant(t.Context(), "victim-tenant")
	ctx = contract.ContextWithPrincipal(ctx, contract.Principal{Subject: "alice", Tenant: "real-tenant"})
	if got := contract.TenantFromContext(ctx); got != "real-tenant" {
		t.Fatalf("pre-auth tenant overrode principal tenant: got %q", got)
	}
	ctx = contract.ContextWithTenant(ctx, "victim-again")
	ctx = contract.ClearPrincipal(ctx)
	if got := contract.TenantFromContext(ctx); got != "" {
		t.Fatalf("ClearPrincipal leaked tenant: got %q", got)
	}
	if _, ok := contract.PrincipalFromContext(nil); ok {
		t.Fatal("nil context should have no principal")
	}
	if contract.ContextWithPrincipal(nil, contract.Principal{}) != nil || contract.ClearPrincipal(nil) != nil {
		t.Fatal("nil context helpers must return nil")
	}
	if err := contract.ApplyOptions[int, func(*int) error](nil, nil, "nil"); err == nil {
		t.Fatal("expected error for nil ApplyOptions target")
	}
	var ce *contract.Error
	if ce.Kind() != contract.KindUnknown || ce.Code() != "" || ce.Message() != "" || ce.Hint() != "" || ce.Fields() != nil || ce.HTTPStatus() != http.StatusInternalServerError {
		t.Fatal("nil *contract.Error getters mismatch")
	}
}

func TestHTTPAuthAdapterURLAndCase(t *testing.T) {
	var seen *http.Request
	adapter := contract.HTTPAuthAdapter(verifierFunc(func(_ context.Context, r *http.Request) (contract.Principal, error) {
		seen = r
		return contract.Principal{Subject: "ok"}, nil
	}))
	_, err := adapter.Authenticate(t.Context(), contract.Credentials{
		Scheme:   "bearer",
		Token:    "ignored",
		Metadata: map[string][]string{"Authorization": {"Bearer keep"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen.URL == nil || seen.URL.Path != "/" {
		t.Fatalf("expected non-nil URL, got %v", seen.URL)
	}
	if got := seen.Header.Get("Authorization"); got != "Bearer keep" {
		t.Fatalf("Authorization clobbered: got %q", got)
	}
}

type verifierFunc func(context.Context, *http.Request) (contract.Principal, error)

func (f verifierFunc) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	return f(ctx, r)
}
