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
func ContextWithRequestID(ctx context.Context, id string) context.Context {
	return withString(ctx, requestIDKey{}, id)
}
func RequestIDFromContext(ctx context.Context) string { return contextString(ctx, requestIDKey{}) }
func ContextWithTraceID(ctx context.Context, id string) context.Context {
	return withString(ctx, traceIDKey{}, id)
}
func TraceIDFromContext(ctx context.Context) string { return contextString(ctx, traceIDKey{}) }
func ContextWithTenant(ctx context.Context, tenant string) context.Context {
	return withString(ctx, tenantKey{}, tenant)
}
func TenantFromContext(ctx context.Context) string {
	if tenant := contextString(ctx, tenantKey{}); tenant != "" || ctx == nil {
		return tenant
	}
	p, _ := ctx.Value(principalKey{}).(Principal)
	return p.Tenant
}
