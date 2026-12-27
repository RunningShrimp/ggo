package contract_test

import (
	"github.com/RunningShrimp/ggo/core/contract"
	"testing"
)

func TestContextIDsAndTenant(t *testing.T) {
	if contract.ContextWithRequestID(nil, "a") != nil || contract.ContextWithTraceID(nil, "b") != nil || contract.ContextWithTenant(nil, "c") != nil || contract.TraceIDFromContext(nil) != "" || contract.RequestIDFromContext(nil) != "" || contract.TenantFromContext(nil) != "" {
		t.Fatal("nil context must be safe")
	}
	ctx := contract.ContextWithPrincipal(t.Context(), contract.Principal{Tenant: "fallback"})
	if contract.TenantFromContext(ctx) != "fallback" {
		t.Fatal("principal tenant missing")
	}
	ctx = contract.ContextWithRequestID(ctx, "r")
	ctx = contract.ContextWithTraceID(ctx, "t")
	ctx = contract.ContextWithTenant(ctx, "explicit")
	if contract.ContextWithTenant(ctx, "") != ctx || contract.ContextWithRequestID(ctx, "") != ctx || contract.ContextWithTraceID(ctx, "") != ctx {
		t.Fatal("empty ID wrapped context")
	}
	if contract.TenantFromContext(ctx) != "explicit" || contract.RequestIDFromContext(ctx) != "r" || contract.TraceIDFromContext(ctx) != "t" {
		t.Fatal("context key collision")
	}
}
