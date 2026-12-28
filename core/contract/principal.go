package contract

import (
	"context"
	"maps"
	"slices"
)

type principalKey struct{}

// Principal represents an authenticated identity and its authorization attributes.
type Principal struct {
	Subject string
	Tenant  string
	Roles   []string
	Perms   map[string]struct{}
	Claims  map[string]any
}

func (p Principal) HasPerm(perm string) bool { _, ok := p.Perms[perm]; return ok }
func (p Principal) HasRole(role string) bool { return slices.Contains(p.Roles, role) }

// Clone returns a deep copy so request handlers cannot mutate shared cached principals.
func (p Principal) Clone() Principal {
	p.Roles, p.Perms = slices.Clone(p.Roles), maps.Clone(p.Perms)
	p.Claims = cloneClaims(p.Claims)
	return p
}

func cloneClaims(src map[string]any) map[string]any {
	cp := maps.Clone(src)
	for k, v := range cp {
		cp[k] = cloneClaimValue(v)
	}
	return cp
}

func cloneClaimValue(v any) any {
	switch tv := v.(type) {
	case []string:
		return slices.Clone(tv)
	case []any:
		cp := make([]any, len(tv))
		for i, elem := range tv {
			cp[i] = cloneClaimValue(elem)
		}
		return cp
	case map[string]string:
		return maps.Clone(tv)
	case map[string]any:
		return cloneClaims(tv)
	default:
		return v
	}
}

// ContextWithPrincipal stores a cloned copy of p in ctx and clears any prior
// pre-auth tenant value so unverified baggage cannot override Principal.Tenant.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	if ctx == nil {
		return nil
	}
	ctx = context.WithValue(ctx, tenantKey{}, "")
	return context.WithValue(ctx, principalKey{}, p.Clone())
}

// ClearPrincipal clears any principal and tenant previously stored in ctx so
// PrincipalFromContext returns (Principal{}, false) and TenantFromContext returns "".
func ClearPrincipal(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	ctx = context.WithValue(ctx, tenantKey{}, "")
	return context.WithValue(ctx, principalKey{}, nil)
}

// PrincipalFromContext retrieves a cloned copy of the principal stored in ctx.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p.Clone(), ok
}
