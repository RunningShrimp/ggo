package contract

import (
	"context"
	"maps"
	"reflect"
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

// HasPerm reports whether p grants perm.
func (p Principal) HasPerm(perm string) bool { _, ok := p.Perms[perm]; return ok }

// HasRole reports whether p holds role.
func (p Principal) HasRole(role string) bool { return slices.Contains(p.Roles, role) }

// Clone returns a deep copy so request handlers cannot mutate shared cached principals.
func (p Principal) Clone() Principal {
	p.Roles, p.Perms = slices.Clone(p.Roles), maps.Clone(p.Perms)
	if p.Claims != nil {
		p.Claims = cloneClaimValue(p.Claims, make(map[cloneKey]any)).(map[string]any)
	}
	return p
}

type cloneKey struct {
	typ reflect.Type
	ptr uintptr
	len int
}

func cloneClaimValue(v any, seen map[cloneKey]any) any {
	switch tv := v.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return tv
	case []byte:
		return slices.Clone(tv)
	case []string:
		return slices.Clone(tv)
	case map[string]string:
		return maps.Clone(tv)
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Map {
		return v
	}
	if rv.IsNil() {
		return v
	}
	key := cloneKey{typ: rv.Type(), ptr: rv.Pointer(), len: rv.Len()}
	if existing, ok := seen[key]; ok {
		return existing
	}
	if rv.Kind() == reflect.Slice {
		cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		seen[key] = cp.Interface()
		for i := range rv.Len() {
			if elem := cloneClaimValue(rv.Index(i).Interface(), seen); elem != nil {
				cp.Index(i).Set(reflect.ValueOf(elem))
			}
		}
		return cp.Interface()
	}
	cp := reflect.MakeMapWithSize(rv.Type(), rv.Len())
	seen[key] = cp.Interface()
	for iter := rv.MapRange(); iter.Next(); {
		if val := cloneClaimValue(iter.Value().Interface(), seen); val == nil {
			cp.SetMapIndex(iter.Key(), reflect.Zero(rv.Type().Elem()))
		} else {
			cp.SetMapIndex(iter.Key(), reflect.ValueOf(val))
		}
	}
	return cp.Interface()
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
