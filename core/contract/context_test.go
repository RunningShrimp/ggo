package contract_test

import (
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

func TestContextIDsAndTenant(t *testing.T) {
	if contract.ContextWithRequestID(nil, "a") != nil ||
		contract.ContextWithTraceID(nil, "b") != nil ||
		contract.ContextWithTenant(nil, "c") != nil ||
		contract.TraceIDFromContext(nil) != "" ||
		contract.RequestIDFromContext(nil) != "" ||
		contract.TenantFromContext(nil) != "" {
		t.Fatal("nil context must be safe")
	}
	unauth := contract.ContextWithTenant(t.Context(), "preauth")
	if contract.TenantFromContext(unauth) != "preauth" {
		t.Fatal("unauthenticated tenant fallback missing")
	}
	ctx := contract.ContextWithPrincipal(unauth, contract.Principal{Tenant: "auth-tenant"})
	if contract.TenantFromContext(ctx) != "auth-tenant" {
		t.Fatal("principal tenant missing")
	}
	ctx = contract.ContextWithRequestID(ctx, "r")
	ctx = contract.ContextWithTraceID(ctx, "t")
	ctx = contract.ContextWithTenant(ctx, "spoofed")
	if contract.ContextWithTenant(ctx, "") != ctx ||
		contract.ContextWithRequestID(ctx, "") != ctx ||
		contract.ContextWithTraceID(ctx, "") != ctx {
		t.Fatal("empty ID wrapped context")
	}
	if contract.TenantFromContext(ctx) != "auth-tenant" ||
		contract.RequestIDFromContext(ctx) != "r" ||
		contract.TraceIDFromContext(ctx) != "t" {
		t.Fatal("authenticated principal tenant must win over tenantKey")
	}
}
