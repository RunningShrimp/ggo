// Package recipes contains application-side integrations, separate from the
// framework modules and from the SDK-free business contract.
package recipes

import (
	"context"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	business "github.com/RunningShrimp/ggo/examples/recipes/contract"
)

type envelopeKey struct{}

// This service uses short, opaque identifiers and tenant-scoped operation keys.
func validID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func validate(in business.WorkflowEnvelope) error {
	_, _, traceOK := httpx.ParseTraceparent(in.TraceParent)
	op, scoped := strings.CutPrefix(in.IdempotencyKey, in.Tenant+"."+in.Subject+".")
	if traceOK && validID(in.Tenant) && validID(in.Subject) && scoped && validID(op) && len(in.Roles) <= 32 {
		for _, role := range in.Roles {
			if !validID(role) {
				return contract.NewError(contract.KindInvalidArgument, "", "invalid workflow role")
			}
		}
		return nil
	}
	return contract.NewError(contract.KindInvalidArgument, "", "invalid workflow envelope")
}

// prepareWorkflow only accepts identities populated by the authenticated edge.
// The caller passes two selected fields, never a complete request or headers.
func prepareWorkflow(ctx context.Context, traceParent, key string) (context.Context, error) {
	p, ok := contract.PrincipalFromContext(ctx)
	if !ok || p.Tenant != contract.TenantFromContext(ctx) {
		return nil, contract.NewError(contract.KindUnauthenticated, "", "trusted principal required")
	}
	in := business.WorkflowEnvelope{
		Tenant: p.Tenant, Subject: p.Subject, Roles: p.Roles,
		TraceParent: traceParent, IdempotencyKey: key,
	}
	if err := validate(in); err != nil {
		return nil, err
	}
	tid, _, _ := httpx.ParseTraceparent(in.TraceParent)
	if id := contract.TraceIDFromContext(ctx); id != "" && id != tid {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "trace mismatch")
	}
	return context.WithValue(ctx, envelopeKey{}, in), nil
}

func envelope(ctx interface{ Value(any) any }) (business.WorkflowEnvelope, error) {
	in, _ := ctx.Value(envelopeKey{}).(business.WorkflowEnvelope)
	return in, validate(in)
}

// restore is only called after envelope validation on an internal channel.
func restore(ctx context.Context, in business.WorkflowEnvelope) context.Context {
	tid, _, _ := httpx.ParseTraceparent(in.TraceParent)
	ctx = contract.ContextWithTraceID(ctx, tid)
	ctx = contract.ContextWithTenant(ctx, in.Tenant)
	ctx = contract.ContextWithPrincipal(ctx, contract.Principal{Tenant: in.Tenant, Subject: in.Subject, Roles: in.Roles})
	return context.WithValue(ctx, envelopeKey{}, in)
}

// Discard dynamic codes, causes, details and messages before journaling.
func failure(err error) (kind contract.ErrorKind, terminal bool) {
	e, _ := contract.ResolveError(err, nil)
	switch e.Kind() {
	case contract.KindInvalidArgument, contract.KindUnauthenticated,
		contract.KindForbidden, contract.KindNotFound, contract.KindConflict:
		return e.Kind(), true
	default:
		return e.Kind(), false
	}
}
