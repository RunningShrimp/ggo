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
	cp := Principal{
		Subject: p.Subject,
		Tenant:  p.Tenant,
		Roles:   slices.Clone(p.Roles),
		Perms:   maps.Clone(p.Perms),
	}
	if p.Claims != nil {
		cp.Claims = make(map[string]any, len(p.Claims))
		for k, v := range p.Claims {
			cp.Claims[k] = cloneClaimValue(v)
		}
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
		cp := make(map[string]any, len(tv))
		for k, val := range tv {
			cp[k] = cloneClaimValue(val)
		}
		return cp
	default:
		return v
	}
}

// ContextWithPrincipal stores a cloned copy of p in ctx.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p.Clone())
}

// ClearPrincipal clears any principal previously stored in ctx so
// PrincipalFromContext returns (Principal{}, false).
func ClearPrincipal(ctx context.Context) context.Context {
	return context.WithValue(ctx, principalKey{}, nil)
}

// PrincipalFromContext retrieves a cloned copy of the principal stored in ctx.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	if !ok {
		return Principal{}, false
	}
	return p.Clone(), true
}
