package client

import (
	"cmp"
	"context"
	"encoding/hex"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	BaggageKeySwimlane = "ggo.swimlane"
	BaggageKeyTenant   = "ggo.tenant"
	BaggageKeyCanary   = "ggo.canary"
)

type Propagator interface {
	Inject(context.Context, map[string]string)
	Extract(context.Context, map[string]string) context.Context
}
type W3CTraceBaggagePropagator struct{}
type baggage struct{}
type traceparent struct{}

func ContextWithBaggage(ctx context.Context, kv map[string]string) context.Context {
	return context.WithValue(contract.ContextWithTenant(ctx, kv[BaggageKeyTenant]), baggage{}, maps.Clone(kv))
}
func BaggageFromContext(ctx context.Context) map[string]string {
	v, _ := ctx.Value(baggage{}).(map[string]string)
	return maps.Clone(v)
}
func SwimlaneFromContext(ctx context.Context) string {
	return BaggageFromContext(ctx)[BaggageKeySwimlane]
}
func baggageKey(k string) bool {
	return k == BaggageKeyCanary || k == BaggageKeySwimlane || k == BaggageKeyTenant
}
func (W3CTraceBaggagePropagator) Extract(ctx context.Context, h map[string]string) context.Context {
	t := h["traceparent"]
	if len(t) == 55 && strings.HasPrefix(t, "00-") && t[35] == '-' && t[52] == '-' && strings.Trim(t[3:35], "0") != "" && strings.Trim(t[36:52], "0") != "" {
		if _, e := hex.DecodeString(t[3:35] + t[36:52] + t[53:]); e == nil {
			ctx = context.WithValue(contract.ContextWithTraceID(ctx, t[3:35]), traceparent{}, t)
		}
	}
	raw := h["baggage"]
	if raw == "" || len(raw) > 1024 || strings.Count(raw, ",") >= 16 {
		return ctx
	}
	kv := map[string]string{}
	for part := range strings.SplitSeq(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		v, _, _ = strings.Cut(v, ";")
		if val, e := url.PathUnescape(v); ok && baggageKey(k) && e == nil && !strings.ContainsAny(val, "\r\n") {
			kv[k] = val
		}
	}
	return ContextWithBaggage(ctx, kv)
}
func (W3CTraceBaggagePropagator) Inject(ctx context.Context, h map[string]string) {
	if t, ok := ctx.Value(traceparent{}).(string); ok {
		h["traceparent"] = t
	}
	delete(h, "baggage")
	parts := []string{}
	kv := BaggageFromContext(ctx)
	for _, k := range []string{BaggageKeyCanary, BaggageKeySwimlane, BaggageKeyTenant} {
		v := kv[k]
		if k == BaggageKeyTenant {
			v = contract.TenantFromContext(ctx)
		}
		if v != "" && len(v) <= 1024 {
			parts = append(parts, k+"="+url.PathEscape(v))
		}
	}
	if b := strings.Join(parts, ","); len(b) > 0 && len(b) <= 1024 {
		h["baggage"] = b
	}
}
func InjectHTTP(ctx context.Context, h http.Header) { inject(ctx, h, W3CTraceBaggagePropagator{}) }
func inject(ctx context.Context, h http.Header, p Propagator) {
	m := map[string]string{}
	h.Del("Baggage")
	p.Inject(ctx, m)
	for k, v := range m {
		h.Set(k, v)
	}
}
func ExtractHTTP(ctx context.Context, h http.Header) context.Context {
	return W3CTraceBaggagePropagator{}.Extract(ctx, map[string]string{"traceparent": h.Get("traceparent"), "baggage": h.Get("baggage")})
}
func InjectMessage(ctx context.Context, m *spi.Message) {
	if m.Headers == nil {
		m.Headers = map[string]string{}
	}
	W3CTraceBaggagePropagator{}.Inject(ctx, m.Headers)
	m.TraceParent = cmp.Or(m.Headers["traceparent"], m.TraceParent)
}
func ExtractMessage(ctx context.Context, m spi.Message) context.Context {
	return W3CTraceBaggagePropagator{}.Extract(ctx, map[string]string{"traceparent": cmp.Or(m.TraceParent, m.Headers["traceparent"]), "baggage": m.Headers["baggage"]})
}
