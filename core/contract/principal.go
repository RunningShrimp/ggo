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
		var seen map[cloneKey]any
		p.Claims = cloneMapAny(p.Claims, &seen)
	}
	return p
}

type cloneKey struct {
	typ reflect.Type
	ptr uintptr
	len int
}

var (
	mapAnyType   = reflect.TypeFor[map[string]any]()
	sliceAnyType = reflect.TypeFor[[]any]()
)

func cloneLeafClaim(v any) (any, bool) {
	switch tv := v.(type) {
	case nil, bool, string, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, float32, float64:
		return tv, true
	case []byte:
		return slices.Clone(tv), true
	case []string:
		return slices.Clone(tv), true
	case map[string]string:
		return maps.Clone(tv), true
	}
	return nil, false
}

func recordSeen(seen *map[cloneKey]any, k cloneKey, v any) {
	if *seen == nil {
		*seen = make(map[cloneKey]any, 4)
	}
	(*seen)[k] = v
}

func cloneMapAny(m map[string]any, seen *map[cloneKey]any) map[string]any {
	if m == nil {
		return nil
	}
	if len(m) == 0 {
		return map[string]any{}
	}
	recorded := *seen != nil
	if recorded {
		if existing, ok := (*seen)[cloneKey{typ: mapAnyType, ptr: reflect.ValueOf(m).Pointer()}]; ok {
			return existing.(map[string]any)
		}
	}
	cp := make(map[string]any, len(m))
	if recorded {
		(*seen)[cloneKey{typ: mapAnyType, ptr: reflect.ValueOf(m).Pointer()}] = cp
	}
	for k, val := range m {
		if leaf, ok := cloneLeafClaim(val); ok {
			cp[k] = leaf
			continue
		}
		if !recorded {
			recordSeen(seen, cloneKey{typ: mapAnyType, ptr: reflect.ValueOf(m).Pointer()}, cp)
			recorded = true
		}
		cp[k] = cloneClaimValue(val, seen)
	}
	return cp
}

func cloneSliceAny(s []any, seen *map[cloneKey]any) []any {
	if s == nil {
		return nil
	}
	if len(s) == 0 {
		return []any{}
	}
	recorded := *seen != nil
	if recorded {
		k := cloneKey{typ: sliceAnyType, ptr: reflect.ValueOf(s).Pointer(), len: len(s)}
		if existing, ok := (*seen)[k]; ok {
			return existing.([]any)
		}
	}
	cp := make([]any, len(s))
	if recorded {
		(*seen)[cloneKey{typ: sliceAnyType, ptr: reflect.ValueOf(s).Pointer(), len: len(s)}] = cp
	}
	for i, elem := range s {
		if leaf, ok := cloneLeafClaim(elem); ok {
			cp[i] = leaf
			continue
		}
		if !recorded {
			recordSeen(seen, cloneKey{typ: sliceAnyType, ptr: reflect.ValueOf(s).Pointer(), len: len(s)}, cp)
			recorded = true
		}
		cp[i] = cloneClaimValue(elem, seen)
	}
	return cp
}

func cloneClaimValue(v any, seen *map[cloneKey]any) any {
	if leaf, ok := cloneLeafClaim(v); ok {
		return leaf
	}
	switch tv := v.(type) {
	case map[string]any:
		return cloneMapAny(tv, seen)
	case []any:
		return cloneSliceAny(tv, seen)
	}
	rv := reflect.ValueOf(v)
	if (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Map) || rv.IsNil() {
		return v
	}
	key := cloneKey{typ: rv.Type(), ptr: rv.Pointer(), len: rv.Len()}
	if *seen != nil {
		if existing, ok := (*seen)[key]; ok {
			return existing
		}
	}
	if rv.Kind() == reflect.Slice {
		cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		recordSeen(seen, key, cp.Interface())
		for i := range rv.Len() {
			if elem := cloneClaimValue(rv.Index(i).Interface(), seen); elem != nil {
				cp.Index(i).Set(reflect.ValueOf(elem))
			}
		}
		return cp.Interface()
	}
	cp := reflect.MakeMapWithSize(rv.Type(), rv.Len())
	recordSeen(seen, key, cp.Interface())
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
