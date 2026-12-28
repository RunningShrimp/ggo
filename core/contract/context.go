package contract

import "context"

type requestIDKey struct{}
type traceIDKey struct{}
type tenantKey struct{}

func withString(ctx context.Context, key any, value string) context.Context {
	if ctx == nil || value == "" {
		return ctx
	}
	return context.WithValue(ctx, key, value)
}

func contextString(ctx context.Context, key any) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(key).(string)
	return s
}

// ContextWithRequestID stores a non-empty request ID in ctx.
func ContextWithRequestID(ctx context.Context, id string) context.Context {
	return withString(ctx, requestIDKey{}, id)
}

// RequestIDFromContext returns the request ID stored in ctx, or "".
func RequestIDFromContext(ctx context.Context) string { return contextString(ctx, requestIDKey{}) }

// ContextWithTraceID stores a non-empty trace ID in ctx.
func ContextWithTraceID(ctx context.Context, id string) context.Context {
	return withString(ctx, traceIDKey{}, id)
}

// TraceIDFromContext returns the trace ID stored in ctx, or "".
func TraceIDFromContext(ctx context.Context) string { return contextString(ctx, traceIDKey{}) }

// ContextWithTenant stores a non-empty pre-authentication tenant hint in ctx.
func ContextWithTenant(ctx context.Context, tenant string) context.Context {
	return withString(ctx, tenantKey{}, tenant)
}

// TenantFromContext returns the authenticated Principal's tenant if present,
// falling back to the unauthenticated tenant value stored via ContextWithTenant.
func TenantFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if p, ok := ctx.Value(principalKey{}).(Principal); ok {
		return p.Tenant
	}
	return contextString(ctx, tenantKey{})
}
